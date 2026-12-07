package seedanceassets

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
)

var tokenStackReferenceImageLimits = map[string]int{
	"seedance-2-0": 9, "seedance-2-0-fast": 9, "seedance-2-0-mini": 9,
	"seedance-2-5": 30, "seedance-2-5-flash": 10,
}

type tokenStackClient struct {
	baseURL string
	key     string
	http    *http.Client
}

func (s tokenStackClient) createGroup(ctx context.Context, _ string, input groupInput) (remoteAsset, error) {
	if input.Description != nil && utf8.RuneCountInString(*input.Description) > 300 {
		return remoteAsset{}, problem(http.StatusBadRequest, "invalid_asset_request", "Description must contain at most 300 characters for this library")
	}
	return s.call(ctx, "CreateAssetGroup", struct {
		Name        string
		GroupType   string
		Description *string `json:",omitempty"`
	}{input.Name, "AIGC", input.Description})
}

func (s tokenStackClient) createImage(ctx context.Context, _ string, groupID string, input imageInput) (remoteAsset, error) {
	if !s.validID(kindGroup, groupID) {
		return remoteAsset{}, invalidResponse()
	}
	asset, err := s.call(ctx, "CreateAsset", struct {
		GroupId, URL, AssetType string
		Name                    *string `json:",omitempty"`
	}{groupID, input.URL, "Image", input.Name})
	// The create response only needs to contain an ID. GetAsset reports readiness.
	asset.MediaType, asset.Status, asset.URI = "Image", "processing", ""
	return asset, err
}

func (s tokenStackClient) getImage(ctx context.Context, id string) (remoteAsset, error) {
	if !s.validID(kindImage, id) {
		return remoteAsset{}, invalidResponse()
	}
	return s.call(ctx, "GetAsset", struct {
		ID string `json:"Id"`
	}{id})
}

func (tokenStackClient) validID(kind, id string) bool {
	prefix := "asset-"
	if kind == kindGroup {
		prefix = "group-"
	}
	suffix, ok := strings.CutPrefix(id, prefix)
	return ok && suffix != "" && len(id) <= 36 && !strings.ContainsFunc(suffix, func(r rune) bool {
		return !('a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' || r == '-')
	})
}

func (s tokenStackClient) call(ctx context.Context, action string, payload any) (remoteAsset, error) {
	body, err := common.Marshal(payload)
	if err != nil {
		return remoteAsset{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		s.baseURL+"/api/v1/private/sd2/assets?Action="+action+"&Version=2024-01-01", bytes.NewReader(body))
	if err != nil {
		return remoteAsset{}, err
	}
	req.Header.Set("Authorization", "Bearer "+s.key)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.http.Do(req)
	if err != nil {
		return remoteAsset{}, upstreamAssetError(0, "")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return remoteAsset{}, upstreamAssetError(resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	var envelope struct {
		ResponseMetadata struct {
			Error *struct{ Code string }
		}
		Result struct {
			ID                string `json:"Id"`
			GroupID           string `json:"GroupId"`
			Status, AssetType string
		}
	}
	if err := common.DecodeJson(io.LimitReader(resp.Body, 64<<10), &envelope); err != nil {
		return remoteAsset{}, invalidResponse()
	}
	if remote := envelope.ResponseMetadata.Error; remote != nil {
		switch remote.Code {
		case "InvalidParameter", "InvalidArgument", "PolicyViolation":
			return remoteAsset{}, upstreamAssetError(http.StatusBadRequest, "")
		case "AssetNotFound", "NotFound", "ResourceNotFound":
			return remoteAsset{}, upstreamAssetError(http.StatusNotFound, "")
		case "Throttling", "TooManyRequests":
			return remoteAsset{}, upstreamAssetError(http.StatusTooManyRequests, resp.Header.Get("Retry-After"))
		default:
			return remoteAsset{}, upstreamAssetError(0, "")
		}
	}
	result := envelope.Result
	asset := remoteAsset{ID: result.ID, GroupID: result.GroupID, MediaType: result.AssetType, Status: strings.ToLower(result.Status)}
	if asset.Status == "active" && s.validID(kindImage, asset.ID) {
		asset.URI = assetScheme + asset.ID
	}
	return asset, nil
}
