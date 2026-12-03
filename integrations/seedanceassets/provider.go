package seedanceassets

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
)

const (
	assetPrefix        = "/v1/seedance/assets"
	assetScheme        = "asset://"
	rutyPlugin         = "ruty-video"
	tokenStackPlugin   = "seedance-metered"
	providerRuty       = "ruty"
	providerTokenStack = "tokenstack"
	checkedStackImages = "X-Modelspan-Metered-Images"
)

type assetProvider interface {
	createGroup(context.Context, string, groupInput) (remoteAsset, error)
	createImage(context.Context, string, string, imageInput) (remoteAsset, error)
	getImage(context.Context, string) (remoteAsset, error)
	validID(kind, id string) bool
}

type assetChannel struct {
	id                  int
	provider, pluginKey string
	accountHash         string
	backend             assetProvider
}

var assetHTTP = &http.Client{
	Timeout:       18 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func configuredAssetChannel(channelID int) (assetChannel, error) {
	channel, err := model.CacheGetChannel(channelID)
	unavailable := problem(http.StatusServiceUnavailable, "asset_account_unavailable", "The asset service is temporarily unavailable")
	if err != nil || channel == nil || channel.Status != common.ChannelStatusEnabled ||
		channel.Type != constant.ChannelTypeTaskPlugin || channel.ChannelInfo.IsMultiKey || channel.Key == "" {
		return assetChannel{}, unavailable
	}
	base := strings.TrimRight(channel.GetBaseURL(), "/")
	asset := assetChannel{id: channel.Id, pluginKey: channel.GetSetting().TaskPluginKey, accountHash: digest(channel.Key)}
	switch asset.pluginKey {
	case rutyPlugin:
		if base != "https://www.ruty.ai" {
			return assetChannel{}, unavailable
		}
		asset.provider, asset.backend = providerRuty, rutyClient{base, channel.Key, assetHTTP}
	case tokenStackPlugin:
		if base != "https://corp.tokenstack.cc" {
			return assetChannel{}, unavailable
		}
		asset.provider, asset.backend = providerTokenStack, tokenStackClient{base, channel.Key, assetHTTP}
	default:
		return assetChannel{}, unavailable
	}
	return asset, nil
}

func (a assetChannel) matches(row resource) bool {
	return row.Provider == a.provider && row.ChannelID == a.id && row.AccountHash == a.accountHash
}

func (a assetChannel) referenceLimits() map[string]int {
	if a.provider == providerTokenStack {
		return tokenStackReferenceImageLimits
	}
	return rutyReferenceImageLimits
}

func upstreamAssetError(status int, retryAfter string) error {
	switch status {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return problem(http.StatusBadRequest, "asset_request_rejected", "The asset provider rejected the request")
	case http.StatusNotFound:
		return problem(http.StatusNotFound, "asset_not_found", "The asset was not found")
	case http.StatusConflict:
		return unknownAssetCreate()
	case http.StatusTooManyRequests:
		err := problem(http.StatusTooManyRequests, "asset_rate_limit", "The asset provider is rate limiting requests")
		if n, parseErr := strconv.Atoi(retryAfter); parseErr == nil && n >= 0 {
			err.retryAfter = strconv.Itoa(n)
		} else if date, parseErr := http.ParseTime(retryAfter); parseErr == nil {
			err.retryAfter = date.Format(http.TimeFormat)
		}
		return err
	default:
		return problem(http.StatusBadGateway, "asset_upstream_unavailable", "The upstream asset service is unavailable")
	}
}

func unknownAssetCreate() *assetError {
	return problem(http.StatusConflict, "asset_upstream_conflict", "The asset provider is still processing this request or its previous result is unknown")
}
