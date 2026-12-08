package seedanceassets

import (
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const arkEndpoint = "https://ark.cn-beijing.volcengineapi.com/"

var projectName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

var nativeID = regexp.MustCompile(`^(asset|group)-[0-9]{14}-[a-z0-9]+$`)

type arkLibrary struct {
	channelID             int
	mode, project, ak, sk string
	client                *http.Client
}

func configuredARK() arkLibrary {
	a := arkLibrary{
		channelID: common.GetEnvOrDefault("MODELSPAN_ARK_ASSET_CHANNEL", 0),
		mode:      os.Getenv("MODELSPAN_ARK_ASSET_MODE"),
		project:   common.GetEnvOrDefaultString("MODELSPAN_ARK_ASSET_PROJECT", "default"),
		ak:        os.Getenv("MODELSPAN_ARK_ASSET_ACCESS_KEY_ID"), sk: os.Getenv("MODELSPAN_ARK_ASSET_SECRET_ACCESS_KEY"),
		client: assetHTTP,
	}
	if a.mode == "" {
		a.mode = "verified"
		if a.ak == "" && a.sk == "" {
			a.mode = "relay"
		}
	}
	return a
}
func (a arkLibrary) validate() error {
	if a.mode == "relay" {
		return nil
	}
	if a.ak == "" || a.sk == "" || (a.mode != "direct" && a.mode != "verified") {
		return errors.New("native asset library needs a paired video channel, an official project credential and mode direct or verified")
	}
	return nil
}
func (a arkLibrary) paired(ch assetChannel) bool {
	if ch.id != a.channelID || ch.pluginKey != tokenStackPlugin {
		return false
	}
	switch a.mode {
	case "direct":
		return ch.provider == providerArk
	case "relay", "verified":
		return ch.provider == providerTokenStack
	default:
		return false
	}
}
func (a arkLibrary) account() string {
	if a.mode == "relay" {
		// resources() also scopes this namespace by the actual channel and credential.
		return digest("ark-relay")
	}
	return digest(a.ak + "\n" + a.project)
}
func validNative(kind, id string) bool {
	prefix := "asset-"
	if kind == "ark_group" {
		prefix = "group-"
	}
	return len(id) <= 36 && strings.HasPrefix(id, prefix) && nativeID.MatchString(id)
}

var arkActions = []string{"CreateAssetGroup", "GetAssetGroup", "ListAssetGroups", "UpdateAssetGroup", "DeleteAssetGroup", "CreateAsset", "GetAsset", "ListAssets", "UpdateAsset", "DeleteAsset"}

// Only these fields from the official API are public. The customer project
// name is an alias, independent of the backing account's project name.
type arkItem struct {
	ID                string                          `json:"Id"`
	GroupID           string                          `json:"GroupId,omitempty"`
	GroupType         string                          `json:",omitempty"`
	AssetType         string                          `json:",omitempty"`
	Name              string                          `json:",omitempty"`
	Description       string                          `json:",omitempty"`
	Status            string                          `json:",omitempty"`
	URL               string                          `json:",omitempty"`
	ProjectName       string                          `json:",omitempty"`
	CreateTime        string                          `json:",omitempty"`
	UpdateTime        string                          `json:",omitempty"`
	LastInferenceTime string                          `json:",omitempty"`
	Moderation        *struct{ Strategy string }      `json:",omitempty"`
	Error             *struct{ Code, Message string } `json:",omitempty"`
}

func namesAssetProvider(raw string) bool {
	decoded, err := url.PathUnescape(raw)
	value := strings.ToLower(decoded)
	return err != nil || strings.Contains(value, providerTokenStack) || strings.Contains(value, "ruty.ai")
}

func (item *arkItem) public(project, sourceURL string) {
	item.ProjectName = project
	if item.URL != "" {
		u, err := url.Parse(item.URL)
		if err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || u.Port() != "" || namesAssetProvider(item.URL) || !(strings.HasSuffix(u.Hostname(), ".volces.com") || strings.HasSuffix(u.Hostname(), ".volcengine.com")) {
			item.URL = ""
		}
	}
	if item.URL == "" && item.Status == "Active" && publicMediaURL(sourceURL) && !namesAssetProvider(sourceURL) {
		item.URL = sourceURL
	}
	if item.Moderation != nil && item.Moderation.Strategy != "Default" {
		item.Moderation = nil
	}
	if item.Error != nil && (item.Error.Code != "" || item.Error.Message != "") {
		item.Error.Code = "AssetProcessingFailed"
		item.Error.Message = "The asset could not be processed"
	}
}

// Before the source URL was stored, only the original CreateAsset payload
// digest was retained. Accept a returned URL for an old asset only when the
// exact creation payload can be reconstructed, including optional fields.
func (item arkItem) matchesOriginalSource(row resource, project string) bool {
	payload := map[string]string{"GroupId": item.GroupID, "AssetType": item.AssetType, "URL": item.URL}
	if row.Name != "" {
		payload["Name"] = row.Name
	}
	matches := func() bool {
		hash, err := assetPayloadHash(payload)
		return err == nil && hash == row.PayloadHash
	}
	if project == "default" && matches() {
		return true
	}
	payload["ProjectName"] = project
	return matches()
}

func (item arkItem) refreshAsset(db *gorm.DB, row *resource, project string) error {
	updates := map[string]any{}
	if row.SourceURL == "" && item.Status == "Active" && publicMediaURL(item.URL) && !namesAssetProvider(item.URL) && item.matchesOriginalSource(*row, project) {
		row.SourceURL = item.URL
		updates["source_url"] = item.URL
	}
	uri := ""
	if item.Status == "Active" {
		uri = assetScheme + item.ID
	}
	status := strings.ToLower(item.Status)
	if row.Status != status || row.UpstreamURI != uri {
		updates["status"], updates["upstream_uri"] = status, uri
	}
	if len(updates) == 0 {
		return nil
	}
	return db.Model(row).Updates(updates).Error
}

type arkResult struct {
	arkItem
	Items                []arkItem
	TotalCount           *int
	PageNumber, PageSize int
	NextToken            string
}

func (a arkLibrary) call(ctx context.Context, channel assetChannel, action string, input map[string]any, official bool) (arkResult, error) {
	var envelope struct {
		ResponseMetadata struct{ Error *struct{ Code string } }
		Result           arkResult
	}
	input = maps.Clone(input)
	target := arkEndpoint
	direct := official && a.mode != "relay"
	if direct {
		input["ProjectName"] = a.project
	} else {
		delete(input, "ProjectName")
		client, ok := channel.backend.(tokenStackClient)
		if !ok {
			return arkResult{}, invalidResponse()
		}
		target = client.baseURL + "/api/v1/private/sd2/assets"
	}
	body, err := common.Marshal(input)
	if err != nil {
		return arkResult{}, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", target+"?Action="+action+"&Version="+arkVersion, bytes.NewReader(body))
	if err != nil {
		return arkResult{}, err
	}
	if direct {
		if err = signOfficial(req, body, a.ak, a.sk); err != nil {
			return arkResult{}, err
		}
	} else {
		req.Header.Set("Authorization", "Bearer "+channel.backend.(tokenStackClient).key)
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return arkResult{}, upstreamAssetError(0, "")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return arkResult{}, upstreamAssetError(resp.StatusCode, "")
	}
	if err := common.DecodeJson(io.LimitReader(resp.Body, 2<<20), &envelope); err != nil {
		return arkResult{}, invalidResponse()
	}
	if envelope.ResponseMetadata.Error != nil {
		return arkResult{}, upstreamAssetError(0, "")
	}
	return envelope.Result, nil
}

func (a arkLibrary) handler(l library) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		q := c.Request.URL.Query()
		action := q.Get("Action")
		if len(q) != 2 || len(q["Action"]) != 1 || len(q["Version"]) != 1 || q.Get("Version") != arkVersion || !slices.Contains(arkActions, action) {
			arkFailure(c, problem(400, "InvalidAction", "Use a supported asset Action and Version 2024-01-01"))
			return
		}
		var input map[string]any
		if err := readCreate(c, &input); err != nil {
			arkFailure(c, err)
			return
		}
		if input == nil {
			arkFailure(c, problem(400, "InvalidParameter", "A JSON object is required"))
			return
		}
		project := "default"
		if v, present := input["ProjectName"]; present {
			name, ok := v.(string)
			if !ok || !projectName.MatchString(name) {
				arkFailure(c, problem(400, "InvalidParameter", "Invalid ProjectName"))
				return
			}
			project = name
		}
		ch, err := l.loadChannel(a.channelID)
		if err != nil {
			arkFailure(c, err)
			return
		}
		if a.validate() != nil || !a.paired(ch) {
			arkFailure(c, problem(503, "ServiceUnavailable", "Native asset registration is unavailable"))
			return
		}
		if _, ok := allowedChannelGroup(c, ch, ""); !ok {
			arkFailure(c, deniedChannel())
			return
		}
		if err := l.claimSignedWrite(c); err != nil {
			arkFailure(c, err)
			return
		}
		result, err := a.dispatch(c, l, ch, action, project, input)
		if err != nil {
			arkFailure(c, err)
			return
		}
		c.JSON(200, gin.H{"ResponseMetadata": arkMetadata(c), "Result": result})
	}
}

func (a arkLibrary) resources(db *gorm.DB, owner int, ch assetChannel) *gorm.DB {
	q := db.Model(&resource{}).Where("owner_id = ? AND channel_id = ? AND provider = ? AND ark_account = ? AND native_id IS NOT NULL", owner, ch.id, ch.provider, a.account())
	if ch.provider != providerArk {
		q = q.Where("account_hash = ?", ch.accountHash)
	}
	return q
}

// Native rows created before public projects were introduced belong to default.
func inProject(name string) func(*gorm.DB) *gorm.DB {
	return func(q *gorm.DB) *gorm.DB {
		equal := "public_project = ?"
		if q.Dialector.Name() == "mysql" {
			// Match the case-sensitive comparison of the other supported
			// databases even when the database uses a case-insensitive collation.
			equal = "BINARY public_project = BINARY ?"
		}
		if name == "default" {
			return q.Where("("+equal+" OR public_project IS NULL OR public_project = '')", name)
		}
		return q.Where(equal, name)
	}
}

func (a arkLibrary) dispatch(c *gin.Context, l library, ch assetChannel, action, project string, input map[string]any) (any, error) {
	db := l.db.WithContext(c.Request.Context())
	owner := c.GetInt("id")
	if strings.HasPrefix(action, "List") {
		return a.list(c, db, owner, ch, action, project, input)
	}
	for k := range input {
		allowed := " Id ProjectName "
		switch action {
		case "CreateAssetGroup":
			allowed = " Name Description GroupType ProjectName "
		case "CreateAsset":
			allowed = " GroupId AssetType Name URL ProjectName "
		case "UpdateAssetGroup":
			allowed += "Name Description "
		case "UpdateAsset":
			allowed += "Name "
		}
		if !slices.Contains(strings.Fields(allowed), k) {
			return nil, problem(400, "InvalidParameter", "Unsupported field for this action")
		}
		if _, ok := input[k].(string); !ok {
			return nil, problem(400, "InvalidParameter", "Invalid field type")
		}
	}
	str := func(k string) string { v, _ := input[k].(string); return v }
	group := strings.HasSuffix(action, "Group")
	if v, ok := input["Name"]; ok && (strings.TrimSpace(v.(string)) == "" || utf8.RuneCountInString(v.(string)) > 64) {
		return nil, problem(400, "InvalidParameter", "Name must contain 1 to 64 characters")
	}
	if utf8.RuneCountInString(str("Description")) > 300 {
		return nil, problem(400, "InvalidParameter", "Description is too long")
	}
	if strings.HasPrefix(action, "Create") {
		row := resource{OwnerID: owner, PublicProject: project, ArkAccount: a.account(), Name: str("Name"), Description: str("Description"), Kind: "ark_group"}
		if group {
			if row.Name == "" || (str("GroupType") != "" && str("GroupType") != "AIGC") {
				return nil, problem(400, "InvalidParameter", "A named AIGC group is required")
			}
			input["GroupType"] = "AIGC"
		} else {
			if !slices.Contains([]string{"Image", "Video", "Audio"}, str("AssetType")) || !publicMediaURL(str("URL")) {
				return nil, problem(400, "InvalidParameter", "Provide a public HTTPS URL and Image, Video or Audio AssetType")
			}
			var parent resource
			if err := a.resources(db, owner, ch).Scopes(inProject(project)).Where("kind = ? AND native_id = ?", "ark_group", str("GroupId")).Take(&parent).Error; err != nil {
				return nil, err
			}
			row.Kind = "ark_" + strings.ToLower(str("AssetType"))
			row.GroupID = parent.ID
			row.SourceURL = str("URL")
		}
		key, err := idempotencyKey(c)
		if err != nil {
			return nil, err
		}
		binding := ch
		if ch.provider == providerArk {
			binding.accountHash = a.account()
		}
		row, inserted, err := reserveAsset(db, binding, row, "ark:"+key, input)
		if err != nil {
			return nil, err
		}
		if row.ArkAccount != a.account() || !ch.matches(row) {
			return nil, unknownAssetCreate()
		}
		// reserveAsset has already verified the digest on an idempotent replay.
		if !group && row.SourceURL == "" && !inserted {
			if err := db.Model(&row).Update("source_url", str("URL")).Error; err != nil {
				return nil, err
			}
		}
		if row.NativeID != nil {
			return gin.H{"Id": *row.NativeID}, nil
		}
		persist, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 30*time.Second)
		defer cancel()
		if row.UpstreamID == "" {
			if !inserted {
				return nil, unknownAssetCreate()
			}
			created, err := a.call(c.Request.Context(), ch, action, input, a.mode == "direct")
			if err != nil {
				return nil, err
			}
			if !validNative(row.Kind, created.ID) {
				return nil, invalidResponse()
			}
			row.UpstreamID = created.ID
			if err := db.WithContext(persist).Model(&resource{}).Where("id = ?", row.ID).Update("upstream_id", row.UpstreamID).Error; err != nil {
				return nil, err
			}
		}
		queryAction := "GetAsset"
		if group {
			queryAction = "GetAssetGroup"
		}
		item, err := a.call(persist, ch, queryAction, map[string]any{"Id": row.UpstreamID}, true)
		if err != nil {
			return nil, problem(503, "AssetVerificationPending", "The resource could not yet be verified")
		}
		if item.ID != row.UpstreamID || (a.mode != "relay" && item.ProjectName != "" && item.ProjectName != a.project) || (!group && (item.GroupID != str("GroupId") || item.AssetType != str("AssetType"))) || (group && item.GroupType != "AIGC") {
			return nil, invalidResponse()
		}
		updates := map[string]any{"native_id": row.UpstreamID, "status": strings.ToLower(item.Status)}
		if !group && item.Status == "Active" {
			updates["upstream_uri"] = assetScheme + item.ID
		}
		res := db.WithContext(persist).Model(&resource{}).Where("id = ?", row.ID).Updates(updates)
		if res.Error != nil {
			return nil, res.Error
		}
		if res.RowsAffected == 0 {
			var count int64
			if err := a.resources(db.WithContext(persist), owner, ch).Where("id = ? AND native_id = ?", row.ID, row.UpstreamID).Count(&count).Error; err != nil {
				return nil, err
			}
			if count != 1 {
				return nil, gorm.ErrRecordNotFound
			}
		}
		return gin.H{"Id": row.UpstreamID}, nil
	}
	id := str("Id")
	kind := "ark_image"
	if group {
		kind = "ark_group"
	}
	if !validNative(kind, id) {
		return nil, gorm.ErrRecordNotFound
	}
	var row resource
	if err := a.resources(db, owner, ch).Scopes(inProject(project)).Where("native_id = ?", id).Take(&row).Error; err != nil {
		return nil, err
	}
	result, err := a.call(c.Request.Context(), ch, action, input, a.mode == "direct" || strings.HasPrefix(action, "Get"))
	if err != nil && (!strings.HasPrefix(action, "Delete") || !isNotFound(err)) {
		return nil, err
	}
	switch {
	case strings.HasPrefix(action, "Get"):
		if result.ID != id || (a.mode != "relay" && result.ProjectName != "" && result.ProjectName != a.project) {
			return nil, invalidResponse()
		}
		if !group {
			var parent resource
			if err := a.resources(db, owner, ch).Scopes(inProject(project)).Where("id = ?", row.GroupID).Take(&parent).Error; err != nil {
				return nil, err
			}
			if parent.NativeID == nil || result.GroupID != *parent.NativeID || "ark_"+strings.ToLower(result.AssetType) != row.Kind {
				return nil, invalidResponse()
			}
			if err := result.refreshAsset(db, &row, project); err != nil {
				return nil, err
			}
		}
		result.arkItem.public(project, row.SourceURL)
		return result.arkItem, nil
	case strings.HasPrefix(action, "Delete"):
		err = db.Transaction(func(tx *gorm.DB) error {
			if group {
				if err := tx.Where("owner_id = ? AND group_id = ?", owner, row.ID).Delete(&resource{}).Error; err != nil {
					return err
				}
			}
			return tx.Delete(&row).Error
		})
		return gin.H{}, err
	default:
		if result.ID != "" && result.ID != id {
			return nil, invalidResponse()
		}
		return gin.H{"Id": id}, nil
	}
}

func isNotFound(err error) bool { var p *assetError; return errors.As(err, &p) && p.status == 404 }

// Scope the upstream listing before it counts or paginates. Passing an empty
// group filter to Ark lists the entire project, so no matching groups must
// always take the local empty-page path.
func (a arkLibrary) list(c *gin.Context, db *gorm.DB, owner int, ch assetChannel, action, project string, input map[string]any) (any, error) {
	for field := range input {
		if !slices.Contains([]string{"Filter", "ProjectName", "PageNumber", "PageSize", "MaxResults", "NextToken", "SortBy", "SortOrder"}, field) {
			return nil, problem(400, "InvalidParameter", "Unsupported listing field")
		}
	}
	filter, ok := input["Filter"].(map[string]any)
	if !ok {
		return nil, problem(400, "InvalidParameter", "Filter must be an object")
	}
	groups := action == "ListAssetGroups"
	for field := range filter {
		if !(field == "GroupType" || field == "GroupIds" || field == "Name" || (!groups && field == "Statuses")) {
			return nil, problem(400, "InvalidParameter", "Unsupported asset filter")
		}
	}
	if kind, _ := filter["GroupType"].(string); (groups || kind != "") && kind != "AIGC" {
		return nil, problem(400, "InvalidParameter", "Use AIGC for GroupType")
	}
	filter["GroupType"] = "AIGC"
	if raw, present := filter["Statuses"]; present {
		values, ok := raw.([]any)
		if !ok {
			return nil, problem(400, "InvalidParameter", "Invalid Statuses")
		}
		for _, v := range values {
			if v != "Active" && v != "Processing" && v != "Failed" {
				return nil, problem(400, "InvalidParameter", "Invalid asset status")
			}
		}
	}
	if raw, present := filter["Name"]; present {
		if text, ok := raw.(string); !ok || len([]rune(text)) > 64 {
			return nil, problem(400, "InvalidParameter", "Invalid asset name filter")
		}
	}
	if raw, present := input["NextToken"]; present {
		if text, ok := raw.(string); !ok || text == "" {
			return nil, problem(400, "InvalidParameter", "Invalid NextToken")
		}
	}
	page, hasPage := input["PageNumber"]
	size, hasSize := input["PageSize"]
	number := func(v any, max int) bool {
		f, ok := v.(float64)
		return ok && f >= 1 && f <= float64(max) && float64(int(f)) == f
	}
	if hasPage || hasSize {
		if input["NextToken"] != nil || input["MaxResults"] != nil || !number(page, 1000000) || !number(size, 100) {
			return nil, problem(400, "InvalidParameter", "Invalid pagination")
		}
	} else if max, ok := input["MaxResults"]; ok && !number(max, 100) {
		return nil, problem(400, "InvalidParameter", "Invalid MaxResults")
	}
	query := a.resources(db, owner, ch).Scopes(inProject(project)).Where("kind = ?", "ark_group")
	if raw, exists := filter["GroupIds"]; exists {
		arr, ok := raw.([]any)
		if !ok {
			return nil, problem(400, "InvalidParameter", "Invalid GroupIds")
		}
		if len(arr) > 0 {
			ids := make([]string, 0, len(arr))
			for _, v := range arr {
				id, ok := v.(string)
				if !ok {
					return nil, problem(400, "InvalidParameter", "Invalid group ID")
				}
				ids = append(ids, id)
			}
			query = query.Where("native_id IN ?", ids)
		}
	}
	var groupRows []resource
	if err := query.Select("id", "native_id").Order("native_id").Find(&groupRows).Error; err != nil {
		return nil, err
	}
	ownedIDs := make([]string, 0, len(groupRows))
	eligible := make(map[string]string, len(groupRows))
	for _, group := range groupRows {
		id := *group.NativeID
		ownedIDs = append(ownedIDs, id)
		eligible[id] = group.ID
	}
	out := gin.H{"Items": []arkItem{}}
	if hasPage {
		out["PageNumber"], out["PageSize"], out["TotalCount"] = page, size, 0
	}
	if len(ownedIDs) == 0 {
		if _, hasCursor := input["NextToken"]; hasCursor {
			return nil, problem(400, "InvalidParameter", "Invalid NextToken")
		}
		return out, nil
	}
	filter["GroupIds"] = ownedIDs
	var result arkResult
	var err error
	if a.mode == "relay" {
		result, err = a.relayList(c.Request.Context(), db, owner, ch, action, project, input, eligible)
	} else {
		result, err = a.call(c.Request.Context(), ch, action, input, true)
	}
	if err != nil {
		return nil, err
	}
	for i := range result.Items {
		item := &result.Items[i]
		if (groups && eligible[item.ID] == "") || (!groups && (!validNative("ark_image", item.ID) || eligible[item.GroupID] == "")) || (a.mode != "relay" && item.ProjectName != "" && item.ProjectName != a.project) {
			return nil, invalidResponse()
		}
		var row resource
		if !groups {
			if err := a.resources(db, owner, ch).Scopes(inProject(project)).Where("native_id = ? AND kind = ? AND group_id = ?", item.ID, "ark_"+strings.ToLower(item.AssetType), eligible[item.GroupID]).Take(&row).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return nil, invalidResponse()
				}
				return nil, err
			}
			if err := item.refreshAsset(db, &row, project); err != nil {
				return nil, err
			}
		}
		item.public(project, row.SourceURL)
	}
	if len(result.Items) > 0 {
		out["Items"] = result.Items
	}
	if hasPage && result.TotalCount != nil {
		out["TotalCount"] = *result.TotalCount
	}
	if !hasPage && result.NextToken != "" {
		out["NextToken"] = result.NextToken
	}
	return out, nil
}
