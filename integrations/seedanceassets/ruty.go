package seedanceassets

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"unicode"

	"github.com/QuantumNous/new-api/common"
)

// Ruty's reference-mode image limits. Flash has an additional 1080p cap.
var rutyReferenceImageLimits = map[string]int{
	"seedance-2-0": 9, "seedance-2-0-fast": 9, "seedance-2-0-mini": 9,
	"seedance-2-5": 30, "seedance-2-5-flash": 30,
}

type rutyClient struct {
	baseURL string
	key     string
	http    *http.Client
}

type remoteAsset struct {
	ID        string `json:"id"`
	GroupID   string `json:"group_id"`
	MediaType string `json:"media_type"`
	Status    string `json:"status"`
	URI       string `json:"uri"`
}

func (r rutyClient) createGroup(ctx context.Context, key string, input groupInput) (remoteAsset, error) {
	return r.call(ctx, http.MethodPost, "/groups", key, input)
}

func (r rutyClient) createImage(ctx context.Context, key, groupID string, input imageInput) (remoteAsset, error) {
	if !r.validID(kindGroup, groupID) {
		return remoteAsset{}, invalidResponse()
	}
	return r.call(ctx, http.MethodPost, "/groups/"+groupID+"/assets", key, input)
}

func (r rutyClient) getImage(ctx context.Context, id string) (remoteAsset, error) {
	if !r.validID(kindImage, id) {
		return remoteAsset{}, invalidResponse()
	}
	return r.call(ctx, http.MethodGet, "/items/"+id, "", nil)
}

func (rutyClient) validID(_, id string) bool {
	return isUUID(id)
}

func (r rutyClient) call(ctx context.Context, method, path, requestKey string, payload any) (remoteAsset, error) {
	var envelope struct {
		Data remoteAsset `json:"data"`
	}
	var body []byte
	if payload != nil {
		var err error
		body, err = common.Marshal(payload)
		if err != nil {
			return envelope.Data, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, r.baseURL+assetPrefix+path, bytes.NewReader(body))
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
		return envelope.Data, upstreamAssetError(0, "")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return envelope.Data, upstreamAssetError(resp.StatusCode, resp.Header.Get("Retry-After"))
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
