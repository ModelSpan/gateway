package seedanceassets

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/integrations/videobilling"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

const checkedImagesHeader = "X-Modelspan-Verified-Images"

type library struct {
	db        *gorm.DB
	channelID int
	loadRuty  func(int) (rutyClient, error)
}

type assetError struct {
	status     int
	code       string
	message    string
	retryAfter string
}

func (e *assetError) Error() string { return e.message }

func problem(status int, code, message string) *assetError {
	return &assetError{status: status, code: code, message: message}
}

func invalidResponse() *assetError {
	return problem(http.StatusBadGateway, "asset_invalid_upstream_response", "The upstream asset response was invalid")
}

func respondError(c *gin.Context, err error) {
	var p *assetError
	if errors.Is(err, gorm.ErrRecordNotFound) {
		p = problem(http.StatusNotFound, "asset_not_found", "The requested asset or group was not found")
	} else if !errors.As(err, &p) {
		common.SysError("ModelSpan asset database operation failed")
		p = problem(http.StatusInternalServerError, "asset_internal_error", "The asset operation failed")
	}
	if p.retryAfter != "" {
		c.Header("Retry-After", p.retryAfter)
	}
	c.AbortWithStatusJSON(p.status, gin.H{"error": gin.H{"code": p.code, "message": p.message, "type": "modelspan_asset_error"}})
}

func configuredLibrary() library {
	return library{model.DB, common.GetEnvOrDefault("MODELSPAN_RUTY_ASSET_CHANNEL", 0), configuredRuty}
}

// Register is the existing ModelSpan route hook. Asset routes additionally
// prevent clients from supplying the private video preflight marker.
func Register(engine *gin.Engine) error {
	engine.Use(func(c *gin.Context) {
		c.Request.Header.Del(checkedImagesHeader)
		c.Next()
	})
	videobilling.Register(engine)
	lib := configuredLibrary()
	if lib.channelID <= 0 {
		return nil
	}
	if common.IsMasterNode {
		if err := lib.db.AutoMigrate(&resource{}); err != nil {
			return fmt.Errorf("migrate ModelSpan Seedance assets: %w", err)
		}
	}
	lib.routes(engine.Group(assetPrefix, middleware.RouteTag("relay"), middleware.TokenAuth(), middleware.UserCriticalRateLimit("seedance_assets")))
	return nil
}

func (l library) routes(group *gin.RouterGroup) {
	group.Use(func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		c.Next()
	})
	group.GET("/groups", l.list(kindGroup))
	group.POST("/groups", l.createGroup)
	group.GET("/groups/:id", l.getGroup)
	group.GET("/groups/:id/assets", l.list(kindImage))
	group.POST("/groups/:id/assets", l.createImage)
	group.GET("/items/:id", l.getImage)
}

func idempotencyKey(c *gin.Context) (string, error) {
	keys := c.Request.Header.Values("Idempotency-Key")
	if len(keys) == 0 {
		return uuid.NewString(), nil
	}
	if len(keys) != 1 || len(keys[0]) == 0 || len(keys[0]) > 128 || strings.ContainsFunc(keys[0], func(r rune) bool { return r < 33 || r > 126 }) {
		return "", problem(http.StatusBadRequest, "invalid_idempotency_key", "Idempotency-Key must contain 1 to 128 printable ASCII characters without spaces")
	}
	return keys[0], nil
}

func readCreate(c *gin.Context, dst any) error {
	if !strings.HasPrefix(c.GetHeader("Content-Type"), "application/json") {
		return problem(http.StatusUnsupportedMediaType, "invalid_content_type", "Use application/json")
	}
	reader := http.MaxBytesReader(c.Writer, c.Request.Body, 32<<10)
	decoder := json.NewDecoder(reader)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return problem(http.StatusBadRequest, "invalid_asset_request", "Send a valid JSON request body")
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return problem(http.StatusBadRequest, "invalid_asset_request", "Send one JSON object")
	}
	return nil
}

// An empty requested model is for library writes, which require access to at
// least one reference-capable model. Generation always supplies its model.
func allowedChannelGroup(c *gin.Context, channelID int, requestedModel string) (string, bool) {
	if pin, exists, _ := service.GetChannelConstraints(c).ResolvedPin(); exists && pin.ChannelId != channelID {
		return "", false
	}
	limited := common.GetContextKeyBool(c, constant.ContextKeyTokenModelLimitEnabled)
	value, _ := common.GetContextKey(c, constant.ContextKeyTokenModelLimit)
	allowed, _ := value.(map[string]bool)
	group := common.GetContextKeyString(c, constant.ContextKeyUsingGroup)
	groups := []string{group}
	if group == "auto" {
		groups = service.GetRequestAutoGroups(c, common.GetContextKeyString(c, constant.ContextKeyUserGroup))
	}
	for _, candidate := range groups {
		for modelName := range rutyReferenceImageLimits {
			if requestedModel != "" && requestedModel != modelName {
				continue
			}
			if (!limited || middleware.TokenModelLimitAllows(allowed, modelName)) && model.IsChannelEnabledForGroupModel(candidate, modelName, channelID) {
				return candidate, true
			}
		}
	}
	return "", false
}

func deniedChannel() *assetError {
	return problem(http.StatusForbidden, "asset_channel_forbidden", "This token cannot use the requested Seedance model or asset channel")
}

type groupInput struct {
	Name        string  `json:"name"`
	Description *string `json:"description,omitempty"`
}

type imageInput struct {
	URL       string  `json:"url"`
	Name      *string `json:"name,omitempty"`
	MediaType string  `json:"media_type,omitempty"`
}

func (l library) createGroup(c *gin.Context) {
	var input groupInput
	if err := readCreate(c, &input); err != nil {
		respondError(c, err)
		return
	}
	description := ""
	if input.Description != nil {
		description = *input.Description
	}
	if strings.TrimSpace(input.Name) == "" || utf8.RuneCountInString(input.Name) > 64 || utf8.RuneCountInString(description) > 512 {
		respondError(c, problem(http.StatusBadRequest, "invalid_asset_request", "Name must contain 1 to 64 characters and description at most 512"))
		return
	}
	if _, ok := allowedChannelGroup(c, l.channelID, ""); !ok {
		respondError(c, deniedChannel())
		return
	}
	client, err := l.loadRuty(l.channelID)
	if err != nil {
		respondError(c, err)
		return
	}
	l.createResource(c, client, resource{OwnerID: c.GetInt("id"), Kind: kindGroup, Provider: providerRuty, Name: input.Name, Description: description}, "/groups", input)
}

func (l library) createImage(c *gin.Context) {
	db := l.db.WithContext(c.Request.Context())
	group, err := owned(db, c.GetInt("id"), kindGroup, c.Param("id"))
	if err != nil {
		respondError(c, err)
		return
	}
	var input imageInput
	if err := readCreate(c, &input); err != nil {
		respondError(c, err)
		return
	}
	name := ""
	if input.Name != nil {
		name = *input.Name
	}
	if !publicMediaURL(input.URL) || (input.Name != nil && (strings.TrimSpace(name) == "" || utf8.RuneCountInString(name) > 64)) || (input.MediaType != "" && input.MediaType != "Image") {
		respondError(c, problem(http.StatusBadRequest, "invalid_asset_request", "Provide a public HTTPS image URL and an optional name of 1 to 64 characters"))
		return
	}
	input.MediaType = "Image"
	if _, ok := allowedChannelGroup(c, group.ChannelID, ""); !ok {
		respondError(c, deniedChannel())
		return
	}
	client, err := l.clientFor(group)
	if err != nil {
		respondError(c, err)
		return
	}
	l.createResource(c, client, resource{OwnerID: group.OwnerID, Kind: kindImage, GroupID: group.ID, Provider: group.Provider, Name: name}, "/groups/"+group.UpstreamID+"/assets", input)
}

func (l library) createResource(c *gin.Context, client rutyClient, row resource, path string, payload any) {
	key, err := idempotencyKey(c)
	if err != nil {
		respondError(c, err)
		return
	}
	saved, err := create(l.db.WithContext(c.Request.Context()), c.Request, client, row, path, key, payload)
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusCreated, gin.H{"data": view(saved, 0)})
}

func (l library) clientFor(row resource) (rutyClient, error) {
	client, err := l.loadRuty(row.ChannelID)
	if err != nil {
		return client, err
	}
	if !client.matches(row) {
		return client, problem(http.StatusServiceUnavailable, "asset_account_unavailable", "The original asset account is unavailable")
	}
	return client, nil
}

type resourceView struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Library     string    `json:"library"`
	Description *string   `json:"description,omitempty"`
	AssetCount  *int64    `json:"asset_count,omitempty"`
	GroupID     string    `json:"group_id,omitempty"`
	MediaType   string    `json:"media_type,omitempty"`
	Status      string    `json:"status,omitempty"`
	URI         *string   `json:"uri,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func view(row resource, count int64) resourceView {
	out := resourceView{ID: row.ID, Name: row.Name, Library: "virtual", CreatedAt: row.CreatedAt.UTC(), UpdatedAt: row.UpdatedAt.UTC()}
	if row.Kind == kindGroup {
		out.Description = &row.Description
		out.AssetCount = &count
	} else {
		out.GroupID, out.MediaType, out.Status = row.GroupID, "Image", row.Status
		uri := ""
		if row.Status == "active" {
			uri = assetScheme + row.ID
		}
		out.URI = &uri
	}
	return out
}

func (l library) list(kind string) gin.HandlerFunc {
	return func(c *gin.Context) {
		page, pErr := strconv.Atoi(c.DefaultQuery("page", "1"))
		size, sErr := strconv.Atoi(c.DefaultQuery("page_size", "20"))
		if pErr != nil || sErr != nil || page < 1 || size < 1 || size > 100 || page-1 > int(^uint(0)>>1)/size {
			respondError(c, problem(http.StatusBadRequest, "invalid_pagination", "Use a positive page and a page_size from 1 to 100"))
			return
		}
		db := l.db.WithContext(c.Request.Context())
		owner, groupID := c.GetInt("id"), ""
		if kind == kindImage {
			group, err := owned(db, owner, kindGroup, c.Param("id"))
			if err != nil {
				respondError(c, err)
				return
			}
			groupID = group.ID
		}
		query := db.Model(&resource{}).Where("owner_id = ? AND kind = ? AND group_id = ? AND upstream_id <> ''", owner, kind, groupID)
		var total int64
		var rows []resource
		if err := query.Count(&total).Error; err != nil {
			respondError(c, err)
			return
		}
		if err := query.Order("created_at DESC, id DESC").Offset((page - 1) * size).Limit(size).Find(&rows).Error; err != nil {
			respondError(c, err)
			return
		}
		counts, err := groupCounts(db, owner, kind, rows)
		if err != nil {
			respondError(c, err)
			return
		}
		items := make([]resourceView, 0, len(rows))
		for _, row := range rows {
			items = append(items, view(row, counts[row.ID]))
		}
		c.JSON(http.StatusOK, gin.H{"data": gin.H{"items": items, "page": page, "page_size": size, "total": total}})
	}
}

func groupCounts(db *gorm.DB, owner int, kind string, rows []resource) (map[string]int64, error) {
	if kind != kindGroup || len(rows) == 0 {
		return nil, nil
	}
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	var result []struct {
		GroupID string
		Count   int64
	}
	if err := db.Model(&resource{}).Select("group_id, count(*) AS count").Where("owner_id = ? AND kind = ? AND group_id IN ? AND upstream_id <> ''", owner, kindImage, ids).Group("group_id").Scan(&result).Error; err != nil {
		return nil, err
	}
	counts := make(map[string]int64, len(result))
	for _, entry := range result {
		counts[entry.GroupID] = entry.Count
	}
	return counts, nil
}

func (l library) getGroup(c *gin.Context) {
	db := l.db.WithContext(c.Request.Context())
	group, err := owned(db, c.GetInt("id"), kindGroup, c.Param("id"))
	if err != nil {
		respondError(c, err)
		return
	}
	counts, err := groupCounts(db, group.OwnerID, kindGroup, []resource{group})
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": view(group, counts[group.ID])})
}

func (l library) getImage(c *gin.Context) {
	db := l.db.WithContext(c.Request.Context())
	row, err := owned(db, c.GetInt("id"), kindImage, c.Param("id"))
	if err != nil {
		respondError(c, err)
		return
	}
	client, err := l.clientFor(row)
	if err != nil {
		respondError(c, err)
		return
	}
	remote, err := client.call(c.Request.Context(), http.MethodGet, "/items/"+row.UpstreamID, "", nil)
	if err != nil {
		respondError(c, err)
		return
	}
	if remote.ID != row.UpstreamID || !validRemoteImage(remote) {
		respondError(c, invalidResponse())
		return
	}
	if remote.Status != row.Status || remote.activeURI() != row.UpstreamURI {
		// An out-of-order processing response must not replace a terminal status.
		update := db.Model(&resource{}).Where("id = ? AND updated_at = ?", row.ID, row.UpdatedAt)
		if remote.Status == "processing" {
			update = update.Where("status = ?", "processing")
		}
		if err := update.Updates(map[string]any{"status": remote.Status, "upstream_uri": remote.activeURI()}).Error; err != nil {
			respondError(c, err)
			return
		}
		row, err = owned(db, row.OwnerID, kindImage, row.ID)
		if err != nil {
			respondError(c, err)
			return
		}
	}
	c.JSON(http.StatusOK, gin.H{"data": view(row, 0)})
}
