package seedanceassets

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"gorm.io/gorm"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/integrations/arkvideo"
	kitdto "github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

const publicVideoRefs = "modelspan_public_video_references"

// PrepareVideoReferences checks customer asset ownership before channel selection.
func PrepareVideoReferences() gin.HandlerFunc {
	return func(c *gin.Context) { configuredLibrary().prepareVideo(c) }
}

func (l library) prepareVideo(c *gin.Context) {
	c.Request.Header.Del(checkedImagesHeader)
	c.Request.Header.Del(checkedStackImages)
	if !strings.HasPrefix(c.GetHeader("Content-Type"), "application/json") {
		c.Next()
		return
	}
	storage, err := common.GetBodyStorage(c)
	if err != nil {
		// The existing video handler owns request-body error rendering.
		c.Next()
		return
	}
	fields, err := common.ReadBodyJSONFields(storage, "image_urls", "content", "model")
	if err != nil || (!fields[0].Exists() && (!fields[1].Exists() || arkvideo.ModelFamily(fields[2].String()) == "")) {
		c.Next()
		return
	}
	if len(l.channelIDs) == 0 && arkvideo.ModelFamily(fields[2].String()) == "" {
		c.Next()
		return
	}
	var body map[string]json.RawMessage
	if err := common.UnmarshalBodyReusable(c, &body); err != nil || body == nil {
		respondError(c, problem(http.StatusBadRequest, "invalid_image_references", "Send one JSON video request"))
		return
	}
	refs := body["image_urls"]
	var parts []map[string]json.RawMessage
	var positions []int
	var mediaTypes, images []string
	native := fields[1].Exists() && !fields[0].Exists()
	var modelName string
	_ = json.Unmarshal(body["model"], &modelName)
	modelName = strings.ToLower(modelName)
	requestedModel := modelName
	if family := arkvideo.ModelFamily(modelName); family != "" {
		modelName = family
	}
	if native {
		if err := common.Unmarshal(body["content"], &parts); err != nil {
			respondError(c, problem(400, "invalid_references", "Invalid content array"))
			return
		}
		for i, part := range parts {
			var typ string
			_ = common.Unmarshal(part["type"], &typ)
			var media struct {
				URL string `json:"url"`
			}
			switch typ {
			case "image_url", "video_url", "audio_url":
			default:
				continue
			}
			if err := common.Unmarshal(part[typ], &media); err != nil || media.URL == "" {
				respondError(c, problem(400, "invalid_references", "Invalid reference URL"))
				return
			}
			images = append(images, media.URL)
			mediaTypes = append(mediaTypes, strings.TrimSuffix(typ, "_url"))
			positions = append(positions, i)
		}
		if len(images) == 0 {
			c.Next()
			return
		}
	}
	videoInput := slices.Contains(mediaTypes, "video")
	if videoInput && c.FullPath() != arkvideo.Path {
		respondError(c, problem(400, "invalid_references", "Submit reference videos through the Ark video generation endpoint"))
		return
	}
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
	if (!native && common.Unmarshal(refs, &images) != nil) || len(images) == 0 || (!native && len(images) > limit) {
		respondError(c, invalidReferenceCount(limit))
		return
	}
	owner := c.GetInt("id")
	var binding resource
	for i, value := range images {
		id, isAsset := strings.CutPrefix(value, assetScheme)
		if !isAsset {
			if !publicMediaURL(value) {
				respondError(c, problem(http.StatusBadRequest, "invalid_image_references", "Reference media require public HTTPS URLs or ModelSpan asset URIs"))
				return
			}
			continue
		}
		if len(l.channelIDs) == 0 {
			respondError(c, gorm.ErrRecordNotFound)
			return
		}
		db := l.db.WithContext(c.Request.Context())
		var row resource
		var err error
		kind := kindImage
		if native {
			kind = mediaTypes[i]
		}
		if validNative("ark_"+kind, id) {
			ark := configuredARK()
			channel, loadErr := l.loadChannel(ark.channelID)
			if loadErr != nil || !ark.paired(channel) {
				err = gorm.ErrRecordNotFound
			} else {
				err = ark.resources(db, owner, channel).Where("kind = ? AND native_id = ?", "ark_"+kind, id).Take(&row).Error
			}
		} else if kind == kindImage {
			row, err = owned(db, owner, kind, id)
		} else {
			err = gorm.ErrRecordNotFound
		}
		if err != nil {
			respondError(c, err)
			return
		}
		if row.Status != "active" || row.UpstreamURI == "" {
			respondError(c, problem(http.StatusConflict, "asset_not_ready", "The asset must be active before it can be used"))
			return
		}
		if binding.ID != "" && !sameAssetAccount(binding, row) {
			respondError(c, problem(http.StatusBadRequest, "incompatible_asset_accounts", "These reference assets cannot be used together"))
			return
		}
		binding = row
		images[i] = row.UpstreamURI
	}
	if binding.ID == "" && !videoInput {
		// Public images and audio can use any metered channel. Bind the validated
		// URLs to its credential after the ordinary distributor selects it.
		c.Set(publicVideoRefs, images)
		for _, id := range l.channelIDs {
			channel, err := l.loadChannel(id)
			if err == nil && channel.pluginKey == rutyPlugin && channel.referenceLimits()[modelName] >= len(images) {
				channel.markImages(c, images, false)
			}
		}
		c.Next()
		return
	}
	var channel assetChannel
	if videoInput {
		// Reference-video pricing and its signed preflight are enabled together
		// on the configured metered route, including for public-only inputs.
		id := common.GetEnvOrDefault("MODELSPAN_TOKENSTACK_ASSET_CHANNEL", 0)
		if id <= 0 || binding.ID != "" && binding.ChannelID != id {
			respondError(c, problem(400, "reference_video_unavailable", "This route cannot use the supplied reference video"))
			return
		}
		if binding.ID == "" {
			channel, err = l.loadChannel(id)
		} else {
			channel, err = l.clientFor(binding)
		}
		if err == nil && (channel.provider != providerTokenStack || channel.pluginKey != tokenStackPlugin) {
			err = problem(400, "reference_video_unavailable", "This route cannot use the supplied reference video")
		}
	} else {
		channel, err = l.clientFor(binding)
	}
	if err != nil {
		respondError(c, err)
		return
	}
	limit = channel.referenceLimits()[modelName]
	if limit == 0 {
		respondError(c, problem(http.StatusBadRequest, "asset_model_unsupported", "This model cannot use assets from the selected library"))
		return
	}
	if !native && len(images) > limit {
		respondError(c, invalidReferenceCount(limit))
		return
	}
	group, allowed := allowedChannelGroup(c, channel, requestedModel)
	if !allowed {
		respondError(c, deniedChannel())
		return
	}
	if native {
		for i, index := range positions {
			part := parts[index]
			key := mediaTypes[i] + "_url"
			var m map[string]json.RawMessage
			if err = common.Unmarshal(part[key], &m); err != nil {
				respondError(c, err)
				return
			}
			m["url"], err = common.Marshal(images[i])
			if err != nil {
				respondError(c, err)
				return
			}
			part[key], err = common.Marshal(m)
			if err != nil {
				respondError(c, err)
				return
			}
		}
		body["content"], err = common.Marshal(parts)
	} else {
		body["image_urls"], err = common.Marshal(images)
	}
	if err != nil {
		respondError(c, err)
		return
	}
	data, err := common.Marshal(body)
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
	channel.markImages(c, images, videoInput)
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

func (a assetChannel) markImages(c *gin.Context, images []string, videoInput bool) {
	prefix := a.accountHash + "\n"
	if videoInput {
		prefix += "reference_video\n"
	}
	marker := digest(prefix + strings.Join(images, "\n"))
	if a.pluginKey == tokenStackPlugin {
		if previous := c.GetHeader(checkedStackImages); previous != "" {
			marker = previous + "," + marker
		}
		c.Request.Header.Set(checkedStackImages, marker)
	} else {
		c.Request.Header.Set(checkedImagesHeader, marker)
	}
}

// LimitVideoSubmitRetries authorizes validated public media for the selected
// metered credential and prevents replaying a create whose response was lost.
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
		if refs := c.GetStringSlice(publicVideoRefs); len(refs) > 0 {
			key := common.GetContextKeyString(c, constant.ContextKeyChannelKey)
			if key != "" {
				selected := assetChannel{pluginKey: tokenStackPlugin, accountHash: digest(key)}
				selected.markImages(c, refs, false)
			}
		}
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

func sameAssetAccount(left, right resource) bool {
	if left.Provider != right.Provider || left.ChannelID != right.ChannelID {
		return false
	}
	if left.Provider == providerArk {
		return left.ArkAccount != "" && left.ArkAccount == right.ArkAccount
	}
	return left.AccountHash == right.AccountHash
}
