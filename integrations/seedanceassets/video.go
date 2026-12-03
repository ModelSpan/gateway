package seedanceassets

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	kitdto "github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

// PrepareVideoReferences checks customer asset ownership before channel selection.
func PrepareVideoReferences() gin.HandlerFunc {
	return func(c *gin.Context) { configuredLibrary().prepareVideo(c) }
}

func (l library) prepareVideo(c *gin.Context) {
	c.Request.Header.Del(checkedImagesHeader)
	c.Request.Header.Del(checkedStackImages)
	if len(l.channelIDs) == 0 || !strings.HasPrefix(c.GetHeader("Content-Type"), "application/json") {
		c.Next()
		return
	}
	storage, err := common.GetBodyStorage(c)
	if err != nil {
		// The existing video handler owns request-body error rendering.
		c.Next()
		return
	}
	fields, err := common.ReadBodyJSONFields(storage, "image_urls")
	if err != nil || !fields[0].Exists() {
		c.Next()
		return
	}
	var body map[string]json.RawMessage
	if err := common.UnmarshalBodyReusable(c, &body); err != nil || body == nil {
		respondError(c, problem(http.StatusBadRequest, "invalid_image_references", "Send one JSON video request"))
		return
	}
	refs := body["image_urls"]
	var modelName string
	_ = json.Unmarshal(body["model"], &modelName)
	modelName = strings.ToLower(modelName)
	limit := rutyReferenceImageLimits[modelName]
	if limit == 0 {
		// A local asset URI must never be sent to a different video model.
		var images []string
		if json.Unmarshal(refs, &images) == nil {
			for _, value := range images {
				if strings.HasPrefix(value, assetScheme) {
					respondError(c, problem(http.StatusBadRequest, "asset_model_unsupported", "Asset references require a supported Seedance model"))
					return
				}
			}
		}
		c.Next()
		return
	}
	var resolution string
	_ = json.Unmarshal(body["resolution"], &resolution)
	if modelName == "seedance-2-5-flash" && strings.EqualFold(resolution, "1080p") {
		limit = 10
	}
	var images []string
	if json.Unmarshal(refs, &images) != nil || len(images) == 0 || len(images) > limit {
		respondError(c, invalidReferenceCount(limit))
		return
	}
	db := l.db.WithContext(c.Request.Context())
	owner := c.GetInt("id")
	var binding resource
	for i, value := range images {
		id, isAsset := strings.CutPrefix(value, assetScheme)
		if !isAsset {
			if !publicMediaURL(value) {
				respondError(c, problem(http.StatusBadRequest, "invalid_image_references", "Reference images require public HTTPS URLs or ModelSpan asset URIs"))
				return
			}
			continue
		}
		row, err := owned(db, owner, kindImage, id)
		if err != nil {
			respondError(c, err)
			return
		}
		if row.Status != "active" || row.UpstreamURI == "" {
			respondError(c, problem(http.StatusConflict, "asset_not_ready", "The asset must be active before it can be used"))
			return
		}
		if binding.ID != "" && (binding.Provider != row.Provider || binding.ChannelID != row.ChannelID || binding.AccountHash != row.AccountHash) {
			respondError(c, problem(http.StatusBadRequest, "incompatible_asset_accounts", "Reference assets must use the same asset channel and upstream account"))
			return
		}
		binding = row
		images[i] = row.UpstreamURI
	}
	if binding.ID == "" {
		// Public URLs don't carry an asset binding. Sign them for each eligible
		// integration and let channel selection use its usual model rules.
		for _, id := range l.channelIDs {
			channel, err := l.loadChannel(id)
			if err == nil && channel.referenceLimits()[modelName] >= len(images) {
				channel.markImages(c, images)
			}
		}
		c.Next()
		return
	}
	channel, err := l.clientFor(binding)
	if err != nil {
		respondError(c, err)
		return
	}
	limit = channel.referenceLimits()[modelName]
	if limit == 0 {
		respondError(c, problem(http.StatusBadRequest, "asset_model_unsupported", "This model cannot use assets from the selected library"))
		return
	}
	if len(images) > limit {
		respondError(c, invalidReferenceCount(limit))
		return
	}
	group, allowed := allowedChannelGroup(c, channel, modelName)
	if !allowed {
		respondError(c, deniedChannel())
		return
	}
	body["image_urls"], err = json.Marshal(images)
	if err != nil {
		respondError(c, err)
		return
	}
	data, err := json.Marshal(body)
	if err != nil {
		respondError(c, err)
		return
	}
	replacement, err := common.CreateBodyStorage(data)
	if err != nil {
		respondError(c, err)
		return
	}
	_ = storage.Close()
	c.Set(common.KeyBodyStorage, replacement)
	c.Request.Body = io.NopCloser(common.NewReplayableBodyReader(replacement))
	c.Request.ContentLength = int64(len(data))
	channel.markImages(c, images)
	if common.GetContextKeyString(c, constant.ContextKeyUsingGroup) == "auto" {
		common.SetContextKey(c, constant.ContextKeyAutoGroup, group)
	}
	constraints := service.GetChannelConstraints(c)
	constraints.AddPin(dto.ChannelPin{
		ChannelId: channel.id, Source: dto.ChannelPinSource("seedance_asset"),
		Rank: dto.PinRankOriginTask, RetryMode: dto.PinRetrySingleAttempt,
	})
	constraints.AddFilter(dto.ChannelFilter{Kind: dto.FilterTaskPluginIdentity, TaskPluginKey: channel.pluginKey})
	c.Next()
}

// Invalid length is checked again once a stored asset selects a channel.
func invalidReferenceCount(limit int) *assetError {
	return problem(http.StatusBadRequest, "invalid_image_references", fmt.Sprintf("image_urls must contain 1 to %d HTTPS URLs or ModelSpan asset URIs for this model and resolution", limit))
}

func (a assetChannel) markImages(c *gin.Context, images []string) {
	marker := digest(a.accountHash + "\n" + strings.Join(images, "\n"))
	if a.pluginKey == tokenStackPlugin {
		if previous := c.GetHeader(checkedStackImages); previous != "" {
			marker = previous + "," + marker
		}
		c.Request.Header.Set(checkedStackImages, marker)
	} else {
		c.Request.Header.Set(checkedImagesHeader, marker)
	}
}

// LimitVideoSubmitRetries keeps retries with the selected integration. A
// metered upstream cannot safely replay a create whose response was lost.
func LimitVideoSubmitRetries(c *gin.Context) {
	settings, _ := common.GetContextKey(c, constant.ContextKeyChannelSetting)
	channel, ok := settings.(kitdto.ChannelSettings)
	if !ok {
		return
	}
	constraints := service.GetChannelConstraints(c)
	switch channel.TaskPluginKey {
	case rutyPlugin:
		constraints.AddFilter(dto.ChannelFilter{Kind: dto.FilterTaskPluginIdentity, TaskPluginKey: rutyPlugin})
		return
	case tokenStackPlugin:
	default:
		return
	}
	channelID := common.GetContextKeyInt(c, constant.ContextKeyChannelId)
	if channelID > 0 {
		constraints.AddPin(dto.ChannelPin{
			ChannelId: channelID, Source: dto.ChannelPinSource("video_single_attempt"),
			Rank: dto.PinRankOriginTask, RetryMode: dto.PinRetrySingleAttempt,
		})
	}
}
