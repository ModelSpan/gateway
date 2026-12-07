package seedanceassets

import (
	"context"
	"crypto/hmac"
	"encoding/base64"
	"encoding/hex"
	"maps"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
)

// The relay only accepts numbered pages and can ignore GroupIds for group
// listings. Count and paginate after restricting each result to the tenant.
func (a arkLibrary) relayList(ctx context.Context, db *gorm.DB, owner int, ch assetChannel, action, project string, input map[string]any, owned map[string]string) (arkResult, error) {
	payload := maps.Clone(input)
	for _, field := range []string{"PageNumber", "PageSize", "MaxResults", "NextToken"} {
		delete(payload, field)
	}
	filterBody, err := common.Marshal(payload)
	if err != nil {
		return arkResult{}, err
	}
	scope := strconv.Itoa(owner) + "\n" + action + "\n" + project + "\n" + string(filterBody)
	cursor := func(offset string) string {
		return offset + "." + hex.EncodeToString(mac([]byte(ch.accountHash), scope+"\n"+offset))
	}
	size, offset := 10, 0
	page, numbered := input["PageNumber"].(float64)
	if numbered {
		size = int(input["PageSize"].(float64))
		offset = (int(page) - 1) * size
	} else {
		if limit, ok := input["MaxResults"].(float64); ok {
			size = int(limit)
		}
		if raw, exists := input["NextToken"]; exists {
			token, _ := raw.(string)
			data, err := base64.RawURLEncoding.DecodeString(token)
			index, _, ok := strings.Cut(string(data), ".")
			n, parseErr := strconv.Atoi(index)
			if err != nil || !ok || parseErr != nil || n < 0 || !hmac.Equal(data, []byte(cursor(index))) {
				return arkResult{}, problem(400, "InvalidParameter", "Invalid NextToken")
			}
			offset = n
		}
	}
	const upstreamPageSize = 100
	payload["PageSize"] = upstreamPageSize
	count := 0
	out := arkResult{Items: []arkItem{}}
	filter := input["Filter"].(map[string]any)
	name, _ := filter["Name"].(string)
	statuses := make(map[string]bool)
	if values, ok := filter["Statuses"].([]any); ok {
		for _, value := range values {
			if status, ok := value.(string); ok {
				statuses[status] = true
			}
		}
	}
	seenPages := make(map[string]bool)
	counted := make(map[string]bool)
	for page := 1; ; page++ {
		payload["PageNumber"] = page
		part, err := a.call(ctx, ch, action, payload, false)
		if err != nil {
			return arkResult{}, err
		}
		if len(part.Items) > 0 {
			last := part.Items[len(part.Items)-1].ID
			if last == "" || seenPages[last] {
				return arkResult{}, invalidResponse()
			}
			seenPages[last] = true
		}
		members := make(map[string]resource)
		if action == "ListAssets" {
			var ids []string
			for _, item := range part.Items {
				if owned[item.GroupID] != "" && validNative("ark_image", item.ID) {
					ids = append(ids, item.ID)
				}
			}
			if len(ids) > 0 {
				var rows []resource
				if err := a.resources(db, owner, ch).Scopes(inProject(project)).
					Select("native_id", "group_id", "kind").Where("native_id IN ?", ids).Find(&rows).Error; err != nil {
					return arkResult{}, err
				}
				for _, row := range rows {
					members[*row.NativeID] = row
				}
			}
		}
		for _, item := range part.Items {
			if action == "ListAssetGroups" {
				if owned[item.ID] == "" {
					continue
				}
			} else {
				row, ok := members[item.ID]
				if !ok || owned[item.GroupID] != row.GroupID || "ark_"+strings.ToLower(item.AssetType) != row.Kind ||
					len(statuses) != 0 && !statuses[item.Status] {
					continue
				}
			}
			if counted[item.ID] || (name != "" && !strings.Contains(item.Name, name)) {
				continue
			}
			counted[item.ID] = true
			if count >= offset && len(out.Items) < size {
				out.Items = append(out.Items, item)
			}
			count++
			if !numbered && count > offset+size {
				out.NextToken = base64.RawURLEncoding.EncodeToString([]byte(cursor(strconv.Itoa(offset + size))))
				return out, nil
			}
		}
		if len(part.Items) < upstreamPageSize || (part.TotalCount != nil && page*upstreamPageSize >= *part.TotalCount) {
			break
		}
	}
	if numbered {
		out.TotalCount = &count
	}
	return out, nil
}
