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
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

// PrepareVideoReferences runs before channel selection and only consumes the
// reference field on supported Ruty models. Other video requests keep their body.
func PrepareVideoReferences() gin.HandlerFunc {
	return func(c *gin.Context) { configuredLibrary().prepareVideo(c) }
}

func (l library) prepareVideo(c *gin.Context) {
	c.Request.Header.Del(checkedImagesHeader)
	if l.channelID <= 0 || !strings.HasPrefix(c.GetHeader("Content-Type"), "application/json") {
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
		respondError(c, problem(http.StatusBadRequest, "invalid_image_references", fmt.Sprintf("image_urls must contain 1 to %d HTTPS URLs or ModelSpan asset URIs for this model and resolution", limit)))
		return
	}
	db := l.db.WithContext(c.Request.Context())
	owner, channelID := c.GetInt("id"), 0
	var boundAccount string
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
		if row.Provider != providerRuty || (channelID != 0 && (channelID != row.ChannelID || boundAccount != row.AccountHash)) {
			respondError(c, problem(http.StatusBadRequest, "incompatible_asset_accounts", "Reference assets must use the same upstream account"))
			return
		}
		channelID, boundAccount = row.ChannelID, row.AccountHash
		images[i] = row.UpstreamURI
	}
	if channelID == 0 {
		channelID = l.channelID
	}
	group, allowed := allowedChannelGroup(c, channelID, modelName)
	if !allowed {
		respondError(c, deniedChannel())
		return
	}
	client, err := l.loadRuty(channelID)
	if err != nil {
		respondError(c, err)
		return
	}
	if boundAccount != "" && boundAccount != client.accountHash {
		respondError(c, problem(http.StatusServiceUnavailable, "asset_account_unavailable", "The original asset account is unavailable"))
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
	c.Request.Header.Set(checkedImagesHeader, digest(client.accountHash+"\n"+strings.Join(images, "\n")))
	if common.GetContextKeyString(c, constant.ContextKeyUsingGroup) == "auto" {
		common.SetContextKey(c, constant.ContextKeyAutoGroup, group)
	}
	constraints := service.GetChannelConstraints(c)
	constraints.AddPin(dto.ChannelPin{
		ChannelId: channelID, Source: dto.ChannelPinSource("seedance_asset"),
		Rank: dto.PinRankOriginTask, RetryMode: dto.PinRetrySingleAttempt,
	})
	constraints.AddFilter(dto.ChannelFilter{Kind: dto.FilterTaskPluginIdentity, TaskPluginKey: rutyPlugin})
	c.Next()
}
