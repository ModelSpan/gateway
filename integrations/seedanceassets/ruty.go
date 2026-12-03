package seedanceassets

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
)

const (
	rutyPlugin  = "ruty-video"
	assetPrefix = "/v1/seedance/assets"
	assetScheme = "asset://"
)

// Ruty's reference-mode image limits. Flash has an additional 1080p cap.
var rutyReferenceImageLimits = map[string]int{
	"seedance-2-0": 9, "seedance-2-0-fast": 9, "seedance-2-0-mini": 9,
	"seedance-2-5": 30, "seedance-2-5-flash": 30,
}

var rutyHTTP = &http.Client{
	Timeout:       18 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

type rutyClient struct {
	channelID   int
	accountHash string
	baseURL     string
	key         string
	http        *http.Client
}

type remoteAsset struct {
	ID        string `json:"id"`
	GroupID   string `json:"group_id"`
	MediaType string `json:"media_type"`
	Status    string `json:"status"`
	URI       string `json:"uri"`
}

func configuredRuty(channelID int) (rutyClient, error) {
	channel, err := model.CacheGetChannel(channelID)
	if err != nil || channel == nil || channel.Status != common.ChannelStatusEnabled ||
		channel.Type != constant.ChannelTypeTaskPlugin || channel.GetSetting().TaskPluginKey != rutyPlugin ||
		channel.ChannelInfo.IsMultiKey || channel.Key == "" {
		return rutyClient{}, problem(http.StatusServiceUnavailable, "asset_account_unavailable", "The asset service is temporarily unavailable")
	}
	base := strings.TrimRight(channel.GetBaseURL(), "/")
	if base != "https://www.ruty.ai" {
		return rutyClient{}, problem(http.StatusServiceUnavailable, "asset_account_unavailable", "The asset service is temporarily unavailable")
	}
	return rutyClient{channel.Id, digest(channel.Key), base, channel.Key, rutyHTTP}, nil
}

func (r rutyClient) matches(row resource) bool {
	return row.Provider == providerRuty && row.ChannelID == r.channelID && row.AccountHash == r.accountHash
}

func (r rutyClient) call(ctx context.Context, method, path, requestKey string, payload []byte) (remoteAsset, error) {
	var envelope struct {
		Data remoteAsset `json:"data"`
	}
	req, err := http.NewRequestWithContext(ctx, method, r.baseURL+assetPrefix+path, bytes.NewReader(payload))
	if err != nil {
		return envelope.Data, err
	}
	req.Header.Set("Authorization", "Bearer "+r.key)
	req.Header.Set("Accept", "application/json")
	if requestKey != "" {
		req.Header.Set("Idempotency-Key", requestKey)
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := r.http.Do(req)
	if err != nil {
		return envelope.Data, problem(http.StatusBadGateway, "asset_upstream_unavailable", "The upstream asset service is unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		switch resp.StatusCode {
		case http.StatusBadRequest, http.StatusUnprocessableEntity:
			return envelope.Data, problem(http.StatusBadRequest, "asset_request_rejected", "The asset provider rejected the request")
		case http.StatusNotFound:
			return envelope.Data, problem(http.StatusNotFound, "asset_not_found", "The asset was not found")
		case http.StatusConflict:
			return envelope.Data, problem(http.StatusConflict, "asset_upstream_conflict", "The asset provider is still processing this request or its previous result is unknown")
		case http.StatusTooManyRequests:
			err := problem(http.StatusTooManyRequests, "asset_rate_limit", "The asset provider is rate limiting requests")
			if n, parseErr := strconv.Atoi(resp.Header.Get("Retry-After")); parseErr == nil && n >= 0 {
				err.retryAfter = strconv.Itoa(n)
			} else if date, parseErr := http.ParseTime(resp.Header.Get("Retry-After")); parseErr == nil {
				err.retryAfter = date.UTC().Format(http.TimeFormat)
			}
			return envelope.Data, err
		default:
			return envelope.Data, problem(http.StatusBadGateway, "asset_upstream_unavailable", "The upstream asset service is unavailable")
		}
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&envelope); err != nil {
		return envelope.Data, invalidResponse()
	}
	return envelope.Data, nil
}

func (r remoteAsset) activeURI() string {
	if r.Status == "active" {
		return r.URI
	}
	return ""
}

func validRemoteImage(asset remoteAsset) bool {
	if asset.MediaType != "Image" {
		return false
	}
	switch asset.Status {
	case "active":
		return strings.HasPrefix(asset.URI, assetScheme) && len(asset.URI) > len(assetScheme) && len(asset.URI) <= 512 && !strings.ContainsFunc(asset.URI, unicode.IsSpace) && !strings.ContainsFunc(asset.URI, unicode.IsControl)
	case "processing", "failed":
		return true
	default:
		return false
	}
}

func publicMediaURL(raw string) bool {
	if len(raw) > 4096 || strings.Contains(raw, `\`) || strings.ContainsFunc(raw, unicode.IsSpace) || strings.ContainsFunc(raw, unicode.IsControl) {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || (u.Port() != "" && u.Port() != "443") {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if !strings.Contains(host, ".") || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return false
	}
	var policy common.SSRFProtection
	return policy.ValidateNetworkTarget(host, 443) == nil
}
