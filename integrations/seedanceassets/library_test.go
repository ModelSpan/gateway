package seedanceassets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/integrations/arkvideo"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pluginkit"
	kitdto "github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

type assetRoundTripper func(*http.Request) (*http.Response, error)

func (f assetRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestReferenceImageLibrary(t *testing.T) {
	const groupUpstream = "181d507e-256b-481b-9c49-b6de4a925a17"
	const imageUpstream = "272d507e-256b-481b-9c49-b6de4a925a17"
	const imageURL = "https://example.com/reference.png"
	const key = "test-channel-credential"
	const videoPath = "/v1/videos"
	const groupPath = assetPrefix + "/groups"

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	previousDB, previousCache := model.DB, common.MemoryCacheEnabled
	model.DB, common.MemoryCacheEnabled = db, true
	t.Cleanup(func() { model.DB, common.MemoryCacheEnabled = previousDB, previousCache; _ = sqlDB.Close() })
	require.NoError(t, db.AutoMigrate(&resource{}, &model.Ability{}, &model.Channel{}))
	channelModels := []string{"seedance-2-0", "seedance-2-0-fast", "seedance-2-0-mini", "seedance-2-5", "seedance-2-5-flash"}
	require.NoError(t, db.Create(&model.Channel{Id: 14, Status: common.ChannelStatusEnabled, Group: "default", Models: strings.Join(channelModels, ",")}).Error)
	for _, name := range channelModels {
		require.NoError(t, db.Create(&model.Ability{Group: "default", Model: name, ChannelId: 14, Enabled: true}).Error)
	}
	model.InitChannelCache()

	groupCreates := 0
	const upstreamURL = "https://www.ruty.ai"
	const privateDetail = "Ruty diagnostics: " + upstreamURL + "/assets/" + imageUpstream + " " + key
	var remoteFailure int
	upstream := &http.Client{Transport: assetRoundTripper(func(req *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		assert.Equal(t, "Bearer "+key, req.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		if remoteFailure < 0 {
			return nil, errors.New(privateDetail)
		}
		if remoteFailure > 0 {
			w.Header().Set("Location", upstreamURL)
			w.Header().Set("X-Provider-Diagnostic", privateDetail)
			w.Header().Set("Retry-After", "17")
			w.WriteHeader(remoteFailure)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": privateDetail})
			return w.Result(), nil
		}
		switch req.Method + " " + req.URL.Path {
		case "POST " + groupPath:
			groupCreates++
			assert.Len(t, req.Header.Get("Idempotency-Key"), 64)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"data":{"id":"` + groupUpstream + `"}}`))
		case "POST " + groupPath + "/" + groupUpstream + "/assets":
			var payload imageInput
			assert.NoError(t, json.NewDecoder(req.Body).Decode(&payload))
			assert.Equal(t, "Image", payload.MediaType)
			assert.Equal(t, imageURL, payload.URL)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"data":{"id":"` + imageUpstream + `","media_type":"Image","status":"processing"}}`))
		case "GET " + assetPrefix + "/items/" + imageUpstream:
			_, _ = w.Write([]byte(`{"data":{"id":"` + imageUpstream + `","media_type":"Image","status":"active","uri":"asset://` + imageUpstream + `","provider":"Ruty","source_url":"` + upstreamURL + `"}}`))
		default:
			t.Errorf("Unexpected asset request: %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
		return w.Result(), nil
	})}
	client := assetChannel{14, providerRuty, rutyPlugin, digest(key), rutyClient{upstreamURL, key, upstream}}
	var unavailable bool
	lib := library{db, []int{14}, func(int) (assetChannel, error) {
		if unavailable {
			return configuredAssetChannel(0)
		}
		return client, nil
	}}

	pluginSource, err := os.ReadFile("../ruty/plugin.js")
	require.NoError(t, err)
	plugin, err := pluginkit.CompilePlugin(string(pluginSource), pluginkit.Options{})
	require.NoError(t, err)
	ctx := context.Background()

	engine := gin.New()
	owner := 1
	var tokenLimits map[string]bool
	engine.Use(func(c *gin.Context) {
		c.Set("id", owner)
		common.SetContextKey(c, constant.ContextKeyUsingGroup, "default")
		if tokenLimits != nil {
			common.SetContextKey(c, constant.ContextKeyTokenModelLimitEnabled, true)
			common.SetContextKey(c, constant.ContextKeyTokenModelLimit, tokenLimits)
		}
		defer common.CleanupBodyStorage(c)
		c.Next()
	})
	lib.routes(engine.Group(assetPrefix))
	engine.POST(videoPath, lib.prepareVideo, func(c *gin.Context) {
		var body map[string]any
		require.NoError(t, common.UnmarshalBodyReusable(c, &body))
		pin, pinned, _ := service.GetChannelConstraints(c).ResolvedPin()
		if pinned {
			assert.Equal(t, 14, pin.ChannelId)
			assert.True(t, service.GetChannelConstraints(c).SuppressesRetry())
		}
		headers := pluginkit.ClientRequestHeaders(c.Request.Header)
		modelName := body["model"].(string)
		if _, references := body["image_urls"]; references {
			assert.NotEmpty(t, headers[checkedImagesHeader])
		}
		decoded, err := plugin.CallProtocolDecode(ctx, 0, "openai_video", pluginkit.ProtocolRequestContext{
			RouteRequestContext: pluginkit.RouteRequestContext{Body: map[string]any{"kind": "json", "value": body}, Headers: headers},
			Protocol:            "openai_video", Operation: "create", Model: modelName,
		})
		require.NoError(t, err)
		driver := map[string]any{"model": modelName, "baseUrl": upstreamURL, "apiKey": key, "publicTaskId": "task_test", "requestBody": decoded.Result["requestBody"], "requestHeaders": headers}
		var descriptor struct{ Body map[string]any }
		require.NoError(t, plugin.Engine.CallJSONInto(ctx, &descriptor, "buildSubmitRequest", driver))
		var usage map[string]any
		require.NoError(t, plugin.Engine.CallJSONInto(ctx, &usage, "extractUsage", driver))
		assert.Equal(t, map[string]any{"seconds": float64(5), "resolution": body["resolution"]}, usage)
		if pinned {
			driver["apiKey"] = "other-account"
			require.ErrorContains(t, plugin.Engine.CallJSONInto(ctx, &descriptor, "buildSubmitRequest", driver), "not verified")
		}
		c.JSON(http.StatusOK, descriptor.Body)
	})
	request := func(method, path, body, idempotency string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(checkedImagesHeader, "client-supplied-marker")
		if idempotency != "" {
			req.Header.Set("Idempotency-Key", idempotency)
		}
		engine.ServeHTTP(w, req)
		if strings.HasPrefix(path, assetPrefix) {
			output := strings.ToLower(w.Body.String())
			assert.NotContains(t, output, "ruty")
			assert.NotContains(t, output, groupUpstream)
			assert.NotContains(t, output, imageUpstream)
			assert.NotContains(t, output, key)
			assert.Empty(t, w.Header().Get("Location"))
			assert.Empty(t, w.Header().Get("X-Provider-Diagnostic"))
		}
		return w
	}
	result := func(w *httptest.ResponseRecorder, status int) resourceView {
		t.Helper()
		require.Equal(t, status, w.Code, w.Body.String())
		var response struct{ Data resourceView }
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
		return response.Data
	}

	tokenLimits = map[string]bool{"seedance-2-0-fast": true}
	group := result(request(http.MethodPost, groupPath, `{"name":"Scene"}`, "group-key"), http.StatusCreated)
	tokenLimits = nil
	assert.NotEqual(t, groupUpstream, group.ID)
	replay := result(request(http.MethodPost, groupPath, `{"name":"Scene"}`, "group-key"), http.StatusCreated)
	assert.Equal(t, group.ID, replay.ID)
	assert.Equal(t, 1, groupCreates)
	assert.Equal(t, http.StatusConflict, request(http.MethodPost, groupPath, `{"name":"Other"}`, "group-key").Code)
	members := groupPath + "/" + group.ID + "/assets"
	image := result(request(http.MethodPost, members, `{"url":"`+imageURL+`"}`, "image-key"), http.StatusCreated)
	assert.Equal(t, "processing", image.Status)
	assert.NotEqual(t, imageUpstream, image.ID)
	read := assetPrefix + "/items/" + image.ID
	localURI := assetScheme + image.ID
	video := `{"model":"seedance-2-5","prompt":"An owl crosses the frame","seconds":5,"resolution":"720p"`
	reference := video + `,"image_urls":["` + localURI + `","` + imageURL + `"]}`
	assert.Equal(t, http.StatusConflict, request(http.MethodPost, videoPath, reference, "").Code)
	active := result(request(http.MethodGet, read, "", ""), http.StatusOK)
	require.NotNil(t, active.URI)
	assert.Equal(t, localURI, *active.URI)
	listing := request(http.MethodGet, groupPath, "", "")
	require.Equal(t, http.StatusOK, listing.Code, listing.Body.String())
	assert.Contains(t, listing.Body.String(), `"asset_count":1`)
	assert.Equal(t, http.StatusOK, request(http.MethodGet, groupPath+"/"+group.ID, "", "").Code)
	assert.Equal(t, http.StatusOK, request(http.MethodGet, members, "", "").Code)

	unavailable = true
	failure := request(http.MethodGet, read, "", "")
	assert.Equal(t, http.StatusServiceUnavailable, failure.Code)
	assert.Contains(t, failure.Body.String(), "The asset service is temporarily unavailable")
	unavailable = false
	for _, test := range []struct {
		given, status int
		code          string
	}{
		{-1, http.StatusBadGateway, "asset_upstream_unavailable"},
		{http.StatusOK, http.StatusBadGateway, "asset_invalid_upstream_response"},
		{http.StatusBadRequest, http.StatusBadRequest, "asset_request_rejected"},
		{http.StatusNotFound, http.StatusNotFound, "asset_not_found"},
		{http.StatusConflict, http.StatusConflict, "asset_upstream_conflict"},
		{http.StatusTooManyRequests, http.StatusTooManyRequests, "asset_rate_limit"},
		{http.StatusServiceUnavailable, http.StatusBadGateway, "asset_upstream_unavailable"},
	} {
		remoteFailure = test.given
		failure = request(http.MethodGet, read, "", "")
		assert.Equal(t, test.status, failure.Code)
		assert.Contains(t, failure.Body.String(), test.code)
		if test.given == http.StatusTooManyRequests {
			assert.Equal(t, "17", failure.Header().Get("Retry-After"))
		} else {
			assert.Empty(t, failure.Header().Get("Retry-After"))
		}
	}
	remoteFailure = 0

	owner = 2
	assert.Equal(t, http.StatusNotFound, request(http.MethodGet, read, "", "").Code)
	assert.Equal(t, http.StatusNotFound, request(http.MethodGet, members, "", "").Code)
	assert.Equal(t, http.StatusNotFound, request(http.MethodPost, videoPath, reference, "").Code)
	assert.Equal(t, http.StatusNotFound, request(http.MethodPost, videoPath, video+`,"image_urls":["asset://`+imageUpstream+`"]}`, "").Code)
	owner = 1
	before := client.accountHash
	client.accountHash = digest("other-account")
	assert.Equal(t, http.StatusServiceUnavailable, request(http.MethodPost, videoPath, reference, "").Code)
	client.accountHash = before
	assert.Equal(t, http.StatusBadRequest, request(http.MethodPost, videoPath, video+`,"image_urls":["https://127.0.0.1/test.png"]}`, "").Code)
	response := request(http.MethodPost, videoPath, reference, "")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	assert.Contains(t, response.Body.String(), `"mode":"reference"`)
	assert.Contains(t, response.Body.String(), `"asset://`+imageUpstream+`"`)
	assert.Contains(t, response.Body.String(), `"`+imageURL+`"`)
	for _, test := range []struct {
		model, resolution, upstream, quality string
		maxImages                            int
	}{
		{"seedance-2-0", "4k", "seedance-2-0-official", "标准", 9},
		{"seedance-2-0-fast", "720p", "seedance-2-0-official", "fast", 9},
		{"seedance-2-0-mini", "720p", "seedance-2-0-official", "mini", 9},
		{"seedance-2-5", "4k", "seedance-2-5", "", 30},
		{"seedance-2-5-flash", "720p", "seedance-2-5-flash", "", 30},
		{"seedance-2-5-flash", "1080p", "seedance-2-5-flash", "", 10},
	} {
		t.Run(test.model+"/"+test.resolution, func(t *testing.T) {
			images := slices.Repeat([]string{imageURL}, test.maxImages)
			images[0] = localURI
			payload := map[string]any{"model": test.model, "prompt": "Use these images", "seconds": 5, "resolution": test.resolution, "image_urls": images}
			body, err := json.Marshal(payload)
			require.NoError(t, err)
			resp := request(http.MethodPost, videoPath, string(body), "")
			require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
			var result struct {
				Model   string   `json:"model_id"`
				Quality string   `json:"quality"`
				URLs    []string `json:"image_urls"`
			}
			require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &result))
			assert.Equal(t, test.upstream, result.Model)
			assert.Equal(t, test.quality, result.Quality)
			assert.Len(t, result.URLs, test.maxImages)
			assert.Equal(t, assetScheme+imageUpstream, result.URLs[0])
			payload["image_urls"] = append(images, imageURL)
			body, err = json.Marshal(payload)
			require.NoError(t, err)
			assert.Equal(t, http.StatusBadRequest, request(http.MethodPost, videoPath, string(body), "").Code)
		})
	}
	tokenLimits = map[string]bool{"seedance-2-0-fast": true}
	assert.Equal(t, http.StatusForbidden, request(http.MethodPost, videoPath, reference, "").Code)
	allowed := strings.Replace(reference, "seedance-2-5", "seedance-2-0-fast", 1)
	assert.Equal(t, http.StatusOK, request(http.MethodPost, videoPath, allowed, "").Code)
	tokenLimits = nil
	response = request(http.MethodPost, videoPath, video+"}", "")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	assert.NotContains(t, response.Body.String(), "image_urls")
	assert.NotContains(t, response.Body.String(), `"mode"`)
}

// A reference URL is usable with only the video channel enabled. Private
// library references still require a registered, customer-owned resource.
func TestPublicReferenceWithoutAssetLibrary(t *testing.T) {
	source, err := os.ReadFile("../tokenstack/plugin.js")
	require.NoError(t, err)
	plugin, err := pluginkit.CompilePlugin(string(source), pluginkit.Options{})
	require.NoError(t, err)
	const key = "selected-test-video-account"
	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		defer common.CleanupBodyStorage(c)
		c.Next()
	})
	engine.POST("/v1/videos", library{}.prepareVideo, func(c *gin.Context) {
		common.SetContextKey(c, constant.ContextKeyChannelId, 17)
		common.SetContextKey(c, constant.ContextKeyChannelKey, key)
		common.SetContextKey(c, constant.ContextKeyChannelSetting, kitdto.ChannelSettings{TaskPluginKey: tokenStackPlugin})
		LimitVideoSubmitRetries(c)
		var body map[string]any
		require.NoError(t, common.UnmarshalBodyReusable(c, &body))
		var result struct{ Body map[string]any }
		driver := gin.H{"model": body["model"], "baseUrl": "https://video.example.com", "apiKey": key,
			"requestBody": body, "requestHeaders": map[string]string{checkedStackImages: c.GetHeader(checkedStackImages)}}
		if err := plugin.Engine.CallJSONInto(t.Context(), &result, "buildSubmitRequest", driver); err != nil {
			c.Status(http.StatusBadRequest)
			return
		}
		c.JSON(http.StatusOK, result.Body["content"])
	})
	const link = "https://media.example.com/leaf.png"
	for _, tc := range []struct {
		name, payload string
		status        int
	}{
		{"Ark image", `{"model":"doubao-seedance-2-0-260128","content":[{"type":"image_url","role":"reference_image","image_url":{"url":"` + link + `"}}]}`, 200},
		{"legacy image", `{"model":"seedance-2-0","prompt":"falling leaf","image_urls":["` + link + `"]}`, 200},
		{"Ark Fast", `{"model":"doubao-seedance-2-0-fast-260128","content":[{"type":"image_url","role":"reference_image","image_url":{"url":"` + link + `"}}]}`, 200},
		{"Ark Mini", `{"model":"doubao-seedance-2-0-mini-260615","content":[{"type":"image_url","role":"reference_image","image_url":{"url":"` + link + `"}}]}`, 200},
		{"Ark Flash", `{"model":"doubao-seedance-2-5-flash-261115","content":[{"type":"image_url","role":"reference_image","image_url":{"url":"` + link + `"}}]}`, 200},
		{"legacy Fast", `{"model":"seedance-2-0-fast","prompt":"falling leaf","image_urls":["` + link + `"]}`, 200},
		{"legacy Mini", `{"model":"seedance-2-0-mini","prompt":"falling leaf","image_urls":["` + link + `"]}`, 200},
		{"legacy Flash", `{"model":"seedance-2-5-flash","prompt":"falling leaf","image_urls":["` + link + `"]}`, 200},
		{"private URI", `{"model":"seedance-2-0","prompt":"falling leaf","image_urls":["asset://asset-20261207123456-abcde"]}`, 404},
		{"invalid media", `{"model":"seedance-2-0","prompt":"falling leaf","image_urls":["https://localhost/leaf.png"]}`, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "/v1/videos", strings.NewReader(tc.payload))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set(checkedStackImages, "untrusted")
			w := httptest.NewRecorder()
			engine.ServeHTTP(w, r)
			require.Equal(t, tc.status, w.Code)
			if tc.status == 200 {
				assert.Contains(t, w.Body.String(), link)
			}
		})
	}
}

func TestTwoAssetChannels(t *testing.T) {
	const rutyGroup = "181d507e-256b-481b-9c49-b6de4a925a17"
	const rutyImage = "272d507e-256b-481b-9c49-b6de4a925a17"
	const stackGroup = "group-20261110201450-8ksn5"
	const stackImage = "asset-20261110201454-r2gs7"
	const publicImage = "https://example.com/reference.png"
	const listPath = assetPrefix + "/groups"
	var driver gorm.Dialector = sqlite.Open(":memory:")
	versionQuery := "SELECT sqlite_version()"
	if dsn := os.Getenv("MODELSPAN_ASSET_TEST_MYSQL_DSN"); dsn != "" {
		driver, versionQuery = mysql.Open(dsn), "SELECT VERSION()"
	}
	if dsn := os.Getenv("MODELSPAN_ASSET_TEST_POSTGRES_DSN"); dsn != "" {
		driver, versionQuery = postgres.Open(dsn), "SHOW server_version"
	}
	db, err := gorm.Open(driver, &gorm.Config{})
	require.NoError(t, err)
	conn, err := db.DB()
	require.NoError(t, err)
	conn.SetMaxOpenConns(1)
	oldDB, oldMemory := model.DB, common.MemoryCacheEnabled
	model.DB, common.MemoryCacheEnabled = db, true
	t.Cleanup(func() {
		model.DB, common.MemoryCacheEnabled = oldDB, oldMemory
		require.NoError(t, conn.Close())
	})
	var version string
	require.NoError(t, db.Raw(versionQuery).Scan(&version).Error)
	t.Logf("%s %s", db.Dialector.Name(), version)
	require.NoError(t, db.AutoMigrate(&resource{}, &model.Ability{}, &model.Channel{}))
	for _, id := range []int{14, 15} {
		models := "seedance-2-5"
		if id == 15 {
			models += ",doubao-seedance-2-5-flash-261115"
		}
		ch := &model.Channel{Id: id, Status: common.ChannelStatusEnabled, Group: "default", Models: models}
		require.NoError(t, db.Create(ch).Error)
		require.NoError(t, ch.AddAbilities(db))
	}
	videoOnly := &model.Channel{Id: 16, Status: common.ChannelStatusEnabled, Group: "default", Models: "seedance-2-0-mini,doubao-seedance-2-0-mini-260615"}
	require.NoError(t, db.Create(videoOnly).Error)
	require.NoError(t, videoOnly.AddAbilities(db))
	model.InitChannelCache()
	ruty := assetChannel{14, providerRuty, rutyPlugin, digest("ruty-credential"), rutyClient{
		baseURL: "https://www.ruty.ai", key: "ruty-credential",
		http: &http.Client{Transport: assetRoundTripper(func(req *http.Request) (*http.Response, error) {
			w := httptest.NewRecorder()
			switch req.URL.Path {
			case listPath:
				_, _ = fmt.Fprintf(w, `{"data":{"id":"%s"}}`, rutyGroup)
			case listPath + "/" + rutyGroup + "/assets", assetPrefix + "/items/" + rutyImage:
				_, _ = fmt.Fprintf(w, `{"data":{"id":"%s","media_type":"Image","status":"active","uri":"asset://%s"}}`, rutyImage, rutyImage)
			default:
				t.Errorf("Unexpected legacy asset request %s", req.URL.Path)
				w.WriteHeader(http.StatusNotFound)
			}
			return w.Result(), nil
		})},
	}}
	groupPosts, imagePosts := 0, 0
	stack := assetChannel{15, providerTokenStack, tokenStackPlugin, digest("stack-credential"), tokenStackClient{
		baseURL: "https://corp.tokenstack.cc", key: "stack-credential",
		http: &http.Client{Transport: assetRoundTripper(func(req *http.Request) (*http.Response, error) {
			assert.Equal(t, "/api/v1/private/sd2/assets", req.URL.Path)
			assert.Equal(t, "2024-01-01", req.URL.Query().Get("Version"))
			assert.Equal(t, "Bearer stack-credential", req.Header.Get("Authorization"))
			assert.Equal(t, http.MethodPost, req.Method)
			assert.Empty(t, req.Header.Get("Idempotency-Key"))
			var body map[string]any
			require.NoError(t, common.DecodeJson(req.Body, &body))
			w := httptest.NewRecorder()
			switch req.URL.Query().Get("Action") {
			case "CreateAssetGroup":
				groupPosts++
				assert.Equal(t, "AIGC", body["GroupType"])
				if body["Name"] == "Uncertain result" {
					return nil, errors.New("provider-private network failure")
				}
				_, _ = fmt.Fprintf(w, `{"Result":{"Id":"%s"}}`, stackGroup)
			case "CreateAsset":
				imagePosts++
				assert.Equal(t, stackGroup, body["GroupId"])
				assert.Equal(t, publicImage, body["URL"])
				assert.Equal(t, "Image", body["AssetType"])
				_, _ = fmt.Fprintf(w, `{"Result":{"Id":"%s"}}`, stackImage)
			case "GetAsset":
				assert.Equal(t, stackImage, body["Id"])
				_, _ = fmt.Fprintf(w, `{"Result":{"Id":"%s","AssetType":"Image","Status":"Active","URL":"https://provider-private.example/signed"}}`, stackImage)
			default:
				t.Errorf("Unexpected new asset request %s", req.URL.RawQuery)
				w.WriteHeader(http.StatusNotFound)
			}
			return w.Result(), nil
		})},
	}}
	ids := []int{14, 15}
	lib := library{db, ids, func(id int) (assetChannel, error) {
		switch id {
		case 14:
			return ruty, nil
		case 15:
			return stack, nil
		default:
			return assetChannel{}, deniedChannel()
		}
	}}
	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		c.Set("id", 1)
		common.SetContextKey(c, constant.ContextKeyUsingGroup, "default")
		defer common.CleanupBodyStorage(c)
		c.Next()
	})
	lib.routes(engine.Group(assetPrefix))
	inspectReferences := func(c *gin.Context) {
		var body map[string]any
		require.NoError(t, common.UnmarshalBodyReusable(c, &body))
		pin, _, _ := service.GetChannelConstraints(c).ResolvedPin()
		c.JSON(http.StatusOK, gin.H{"channel": pin.ChannelId, "body": body,
			"legacy_marker": c.GetHeader(checkedImagesHeader), "new_marker": c.GetHeader(checkedStackImages)})
	}
	engine.POST("/v1/videos", lib.prepareVideo, inspectReferences)
	engine.POST(arkvideo.Path, lib.prepareVideo, inspectReferences)
	request := func(method, path string, body any, key string, status int) *httptest.ResponseRecorder {
		t.Helper()
		data, err := common.Marshal(body)
		require.NoError(t, err)
		req := httptest.NewRequest(method, path, strings.NewReader(string(data)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(checkedStackImages, "client-injected")
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		require.Equal(t, status, rec.Code, rec.Body.String())
		if strings.HasPrefix(path, assetPrefix) {
			for _, private := range []string{rutyGroup, rutyImage, stackGroup, stackImage, "provider-private", "tokenstack", "stack-credential"} {
				assert.NotContains(t, rec.Body.String(), private)
			}
		}
		return rec
	}
	item := func(rec *httptest.ResponseRecorder) resourceView {
		t.Helper()
		var data struct{ Data resourceView }
		require.NoError(t, common.Unmarshal(rec.Body.Bytes(), &data))
		require.NotEmpty(t, data.Data.ID)
		return data.Data
	}
	createGroup := func(name, key string, status int) *httptest.ResponseRecorder {
		return request(http.MethodPost, listPath, gin.H{"name": name}, key, status)
	}
	createImage := func(group resourceView, key string) resourceView {
		t.Helper()
		created := item(request(http.MethodPost, listPath+"/"+group.ID+"/assets", gin.H{"url": publicImage}, key, http.StatusCreated))
		return item(request(http.MethodGet, assetPrefix+"/items/"+created.ID, nil, "", http.StatusOK))
	}
	legacy := item(createGroup("Legacy", "group-legacy", http.StatusCreated))
	ids[0], ids[1] = 15, 14
	replayed := item(createGroup("Legacy", "group-legacy", http.StatusCreated))
	assert.Equal(t, legacy.ID, replayed.ID)
	assert.Zero(t, groupPosts)
	current := item(createGroup("Current", "group-new", http.StatusCreated))
	assert.Equal(t, current.ID, item(createGroup("Current", "group-new", http.StatusCreated)).ID)
	assert.Equal(t, 1, groupPosts)
	oldAsset := createImage(legacy, "image-legacy")
	newAsset := createImage(current, "image-new")
	require.Equal(t, "active", newAsset.Status)
	require.NotNil(t, newAsset.URI)
	assert.Equal(t, assetScheme+newAsset.ID, *newAsset.URI)
	assert.Equal(t, 1, imagePosts)
	t.Setenv("MODELSPAN_ARK_ASSET_MODE", "relay")
	t.Setenv("MODELSPAN_ARK_ASSET_CHANNEL", "15")
	t.Setenv("MODELSPAN_TOKENSTACK_ASSET_CHANNEL", "15")
	videoID := "asset-20261210000100-f001"
	videoURI := assetScheme + videoID
	clip := resource{ID: common.GetUUID(), OwnerID: 1, Kind: "ark_video", ChannelID: stack.id, Provider: stack.provider,
		AccountHash: stack.accountHash, ArkAccount: configuredARK().account(), NativeID: &videoID, UpstreamID: videoID,
		UpstreamURI: videoURI, Status: "active", RequestKey: digest(videoID)}
	require.NoError(t, db.Create(&clip).Error)
	videoPart := func(kind, url string) gin.H {
		return gin.H{"type": kind + "_url", kind + "_url": gin.H{"url": url}, "role": "reference_" + kind}
	}
	videoBody := func(parts ...gin.H) gin.H { return gin.H{"model": "seedance-2-5", "content": parts} }
	const publicVideo = "https://example.com/reference.mp4"
	const publicAudio = "https://example.com/reference.mp3"
	source, err := os.ReadFile("../tokenstack/plugin.js")
	require.NoError(t, err)
	plugin, err := pluginkit.CompilePlugin(string(source), pluginkit.Options{})
	require.NoError(t, err)
	for _, tc := range []struct {
		parts []gin.H
		urls  []string
	}{
		{[]gin.H{videoPart("video", publicVideo)}, []string{publicVideo}},
		{[]gin.H{videoPart("audio", publicAudio), videoPart("video", videoURI), videoPart("image", *newAsset.URI)}, []string{publicAudio, videoURI, assetScheme + stackImage}},
	} {
		reply := request(http.MethodPost, arkvideo.Path, videoBody(tc.parts...), "", http.StatusOK)
		var routed struct {
			Channel int
			Body    map[string]any
			Marker  string `json:"new_marker"`
			Legacy  string `json:"legacy_marker"`
		}
		require.NoError(t, common.Unmarshal(reply.Body.Bytes(), &routed))
		assert.Equal(t, stack.id, routed.Channel)
		assert.Equal(t, digest(stack.accountHash+"\nreference_video\n"+strings.Join(tc.urls, "\n")), routed.Marker)
		assert.Empty(t, routed.Legacy)
		driver := map[string]any{"model": "seedance-2-5", "upstreamModel": "doubao-seedance-2-5-260628", "baseUrl": "https://corp.tokenstack.cc", "apiKey": "stack-credential",
			"requestBody": routed.Body, "requestHeaders": map[string]string{checkedStackImages: routed.Marker}, "config": map[string]any{"videoAssetModels": map[string]bool{"seedance-2-5": true}}}
		var submission struct{ Body map[string]any }
		require.NoError(t, plugin.Engine.CallJSONInto(t.Context(), &submission, "buildSubmitRequest", driver))
		assert.Equal(t, routed.Body["content"], submission.Body["content"])
		driver["requestHeaders"] = map[string]string{checkedStackImages: digest(stack.accountHash + "\n" + strings.Join(tc.urls, "\n"))}
		require.ErrorContains(t, plugin.Engine.CallJSONInto(t.Context(), &submission, "buildSubmitRequest", driver), "not verified")
	}
	request(http.MethodPost, "/v1/videos", videoBody(videoPart("video", publicVideo)), "", http.StatusBadRequest)
	request(http.MethodPost, arkvideo.Path, videoBody(videoPart("video", *newAsset.URI)), "", http.StatusNotFound)
	request(http.MethodPost, arkvideo.Path, videoBody(videoPart("video", publicVideo), videoPart("image", *oldAsset.URI)), "", http.StatusBadRequest)
	require.NoError(t, db.Model(&clip).Update("owner_id", 2).Error)
	request(http.MethodPost, arkvideo.Path, videoBody(videoPart("video", videoURI)), "", http.StatusNotFound)
	require.NoError(t, db.Model(&clip).Updates(map[string]any{"owner_id": 1, "status": "processing"}).Error)
	request(http.MethodPost, arkvideo.Path, videoBody(videoPart("video", videoURI)), "", http.StatusConflict)
	flashRequest := gin.H{"model": "doubao-seedance-2-5-flash-261115", "prompt": "An owl in flight", "image_urls": []string{*newAsset.URI}}
	verified := request(http.MethodPost, "/v1/videos", flashRequest, "", http.StatusOK)
	assert.Contains(t, verified.Body.String(), "asset://"+stackImage)
	images := slices.Repeat([]string{*newAsset.URI}, 11)
	flashRequest["image_urls"] = images
	request(http.MethodPost, "/v1/videos", flashRequest, "", http.StatusBadRequest)
	// Mini is enabled on a separate video account. Neither protocol may
	// forward a registered asset from the original library account to Mini.
	privateRef := gin.H{"model": "seedance-2-0-mini", "prompt": "A bird", "image_urls": []string{*newAsset.URI}}
	rejected := request(http.MethodPost, "/v1/videos", privateRef, "", http.StatusForbidden)
	assert.Contains(t, rejected.Body.String(), "asset_channel_forbidden")
	privateArk := gin.H{"model": "doubao-seedance-2-0-mini-260615", "content": []gin.H{{"type": "image_url", "role": "reference_image", "image_url": gin.H{"url": *newAsset.URI}}}}
	rejected = request(http.MethodPost, "/v1/videos", privateArk, "", http.StatusForbidden)
	assert.Contains(t, rejected.Body.String(), "asset_channel_forbidden")
	createGroup("Uncertain result", "group-timeout", http.StatusBadGateway)
	createGroup("Uncertain result", "group-timeout", http.StatusConflict)
	assert.Equal(t, 2, groupPosts)

	videoRequest := func(status int, images ...string) *httptest.ResponseRecorder {
		return request(http.MethodPost, "/v1/videos", gin.H{"model": "seedance-2-5",
			"prompt": "An owl in flight", "seconds": 5, "resolution": "720p", "image_urls": images}, "", status)
	}
	oldVideo := videoRequest(http.StatusOK, *oldAsset.URI)
	assert.Contains(t, oldVideo.Body.String(), `"channel":14`)
	assert.Contains(t, oldVideo.Body.String(), "asset://"+rutyImage)
	newVideo := videoRequest(http.StatusOK, *newAsset.URI, publicImage)
	assert.Contains(t, newVideo.Body.String(), `"channel":15`)
	videoRequest(http.StatusBadRequest, *oldAsset.URI, *newAsset.URI)
	publicOnly := videoRequest(http.StatusOK, publicImage)
	assert.Contains(t, publicOnly.Body.String(), `"channel":0`)
	assert.NotContains(t, publicOnly.Body.String(), "client-injected")

	var preflight struct {
		Body   map[string]any
		Marker string `json:"new_marker"`
	}
	require.NoError(t, common.Unmarshal(newVideo.Body.Bytes(), &preflight))
	driverCtx := map[string]any{"model": "seedance-2-5", "upstreamModel": "doubao-seedance-2-5-260628", "baseUrl": "https://corp.tokenstack.cc", "apiKey": "stack-credential",
		"requestBody": preflight.Body, "requestHeaders": map[string]string{checkedStackImages: preflight.Marker}}
	ctx := context.Background()
	var submission struct {
		URL  string
		Body map[string]any
	}
	require.NoError(t, plugin.Engine.CallJSONInto(ctx, &submission, "buildSubmitRequest", driverCtx))
	assert.Equal(t, "https://corp.tokenstack.cc/api/v1/private/sd2/generations/tasks", submission.URL)
	assert.Equal(t, "doubao-seedance-2-5-260628", submission.Body["model"])
	assert.Equal(t, 5.0, submission.Body["duration"])
	assert.Equal(t, "720p", submission.Body["resolution"])
	assert.Equal(t, []any{
		map[string]any{"type": "text", "text": "An owl in flight"},
		map[string]any{"type": "image_url", "role": "reference_image", "image_url": map[string]any{"url": "asset://" + stackImage}},
		map[string]any{"type": "image_url", "role": "reference_image", "image_url": map[string]any{"url": publicImage}},
	}, submission.Body["content"])
	driverCtx["apiKey"] = "different-account"
	require.ErrorContains(t, plugin.Engine.CallJSONInto(ctx, &submission, "buildSubmitRequest", driverCtx), "not verified")
	var usage map[string]any
	require.NoError(t, plugin.Engine.CallJSONInto(ctx, &usage, "extractUsage", driverCtx))
	assert.Equal(t, map[string]any{"tokens": 108900.0, "resolution": "720p", "video_input": false}, usage)
	var remote map[string]any
	require.NoError(t, common.UnmarshalJsonStr(`{"status":"succeeded","volc_task_id":"cgt-private","usage":{"total_tokens":108000},"content":{"video_url":"https://ark-acg-cn-beijing.tos-cn-beijing.volces.com/path.mp4?signature=private"}}`, &remote))
	require.NoError(t, plugin.Engine.CallJSONInto(ctx, &usage, "extractUsageOnComplete", nil, nil, remote))
	assert.Equal(t, 108000.0, usage["tokens"])
	var video map[string]any
	require.NoError(t, plugin.Engine.CallPathInto(ctx, &video, "protocols", []string{"openai_video", "render"}, nil,
		map[string]any{"task_id": "task_public", "status": "SUCCESS", "data": remote}))
	assert.Equal(t, map[string]any{"video_url": "https://ark-acg-cn-beijing.tos-cn-beijing.volces.com/path.mp4?signature=private"}, video)

	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	common.SetContextKey(c, constant.ContextKeyChannelId, 15)
	common.SetContextKey(c, constant.ContextKeyChannelSetting, kitdto.ChannelSettings{TaskPluginKey: tokenStackPlugin})
	LimitVideoSubmitRetries(c)
	assert.True(t, service.GetChannelConstraints(c).SuppressesRetry())
}

func TestArkAssetLifecycle(t *testing.T) {
	for _, mode := range []string{"verified", "relay"} {
		t.Run(mode, func(t *testing.T) { testArkAssetLifecycle(t, mode) })
	}
}

func TestArkAssetProcessingError(t *testing.T) {
	for _, tc := range []struct{ kind, code, raw, wantCode, want string }{
		{"Video", "InvalidParameter.WidthTooLarge", "", "InvalidParameter.WidthTooLarge", "The media width exceeds the supported maximum."},
		{"Image", "HeightTooSmall", "", "HeightTooSmall", "The image must be at least 300 pixels tall."},
		{"Image", "InvalidParameter", "Unsupported media format.", "InvalidParameter", "Use a supported media format that matches AssetType."},
		{"Audio", "InvalidParameter", "The media file is too large.", "InvalidParameter", "Reduce the file size and register the asset again."},
		{"Image", "InvalidParameter", "Unsupported media format. provider diagnostics", "InvalidParameter", "Check the supplied media and its parameters."},
		{"Image", "InputImageSensitiveContentDetected.PolicyViolation", "private details", "InputImageSensitiveContentDetected.PolicyViolation", "The asset was restricted during content review."},
		{"Image", "PolicyViolation", "private details", "PolicyViolation", "The asset was restricted during content review."},
		{"Image", "InvalidParameter.InternalError", "upstream-only code", "AssetProcessingFailed", "The asset could not be processed"},
	} {
		got := (&arkProcessingError{tc.code, tc.raw}).public(true, tc.kind)
		assert.Equal(t, &arkProcessingError{tc.wantCode, tc.want}, got)
	}
	var absent *arkProcessingError
	assert.Equal(t, &arkProcessingError{"AssetProcessingFailed", "The asset could not be processed"}, absent.public(true, "Image"))
	assert.Nil(t, absent.public(false, "Image"))
	assert.Equal(t, &arkProcessingError{}, (&arkProcessingError{}).public(false, "Image"))
}

func testArkAssetLifecycle(t *testing.T, mode string) {
	// The two optional DSNs must refer to disposable, initially empty databases.
	var driver gorm.Dialector = sqlite.Open(":memory:")
	versionQuery := "SELECT sqlite_version()"
	if dsn := os.Getenv("MODELSPAN_TEST_MYSQL_DSN"); dsn != "" {
		driver, versionQuery = mysql.Open(dsn), "SELECT VERSION()"
	}
	if dsn := os.Getenv("MODELSPAN_TEST_POSTGRES_DSN"); dsn != "" {
		driver, versionQuery = postgres.Open(dsn), "SHOW server_version"
	}
	db, err := gorm.Open(driver, &gorm.Config{})
	require.NoError(t, err)
	conn, err := db.DB()
	require.NoError(t, err)
	conn.SetMaxOpenConns(1)
	oldDB, oldMemory := model.DB, common.MemoryCacheEnabled
	model.DB, common.MemoryCacheEnabled = db, true
	t.Cleanup(func() { model.DB, common.MemoryCacheEnabled = oldDB, oldMemory; require.NoError(t, conn.Close()) })
	var version string
	require.NoError(t, db.Raw(versionQuery).Scan(&version).Error)
	t.Log(db.Dialector.Name(), version)
	// Initialize dialect-specific quoted token/group columns as in startup.
	previousType, previousLogType := common.MainDatabaseType(), common.LogDatabaseType()
	previousLog, previousMaster := model.LOG_DB, common.IsMasterNode
	common.SetMainDatabaseType(common.DatabaseType(db.Dialector.Name()))
	common.IsMasterNode = false
	t.Setenv("LOG_SQL_DSN", "")
	require.NoError(t, model.InitLogDB())
	t.Cleanup(func() {
		common.SetMainDatabaseType(previousType)
		_ = model.InitLogDB()
		common.SetLogDatabaseType(previousLogType)
		model.LOG_DB, common.IsMasterNode = previousLog, previousMaster
	})
	// Verify both a fresh table and a real upgrade from the released UUID
	// layout on every invocation. The namespacing is needed because PostgreSQL
	// index names are schema-wide, including those on the actual resource table.
	for _, layout := range []string{"fresh", "uuid", "native", "project"} {
		suffix := strings.ReplaceAll(common.GetUUID(), "-", "")[:9]
		table := "ms_asset_migration_" + suffix
		var before, after []reflect.StructField
		for f := range reflect.TypeFor[resource]().Fields() {
			f.Tag = reflect.StructTag(strings.ReplaceAll(string(f.Tag), "idx_modelspan_asset_", "ix_"+suffix+"_"))
			after = append(after, f)
			if f.Name != "SourceURL" && (layout == "project" || f.Name != "PublicProject") && (layout != "uuid" || f.Name != "NativeID" && f.Name != "ArkAccount") {
				before = append(before, f)
			}
		}
		t.Cleanup(func() { require.NoError(t, db.Migrator().DropTable(table)) })
		col := func(fields []reflect.StructField) any { return reflect.New(reflect.StructOf(fields)).Interface() }
		const oldUUID = "236e4e7c-eadc-45c8-a82a-8d323448d298"
		if layout != "fresh" {
			prior := col(before)
			require.NoError(t, db.Table(table).AutoMigrate(prior))
			val := reflect.ValueOf(prior).Elem()
			for k, v := range map[string]string{"ID": oldUUID, "Kind": "image", "UpstreamID": "existing-reference", "UpstreamURI": "asset://existing-reference", "RequestKey": digest("old-idempotency")} {
				val.FieldByName(k).SetString(v)
			}
			if layout == "project" {
				val.FieldByName("PublicProject").SetString("default")
			}
			if layout == "native" || layout == "project" {
				id := "asset-20261201000000-old"
				val.FieldByName("NativeID").Set(reflect.ValueOf(&id))
				val.FieldByName("ArkAccount").SetString("old-account")
			}
			require.NoError(t, db.Table(table).Create(prior).Error)
		}
		for range 2 {
			require.NoError(t, db.Table(table).AutoMigrate(col(after)))
		}
		if layout != "fresh" {
			var old resource
			require.NoError(t, db.Table(table).Where("id = ?", oldUUID).Take(&old).Error)
			assert.Equal(t, "asset://existing-reference", old.UpstreamURI)
			if layout == "project" {
				assert.Equal(t, "default", old.PublicProject)
			} else {
				assert.Empty(t, old.PublicProject)
			}
			var withoutSource int64
			require.NoError(t, db.Table(table).Where("id = ? AND source_url IS NULL", oldUUID).Count(&withoutSource).Error)
			assert.EqualValues(t, 1, withoutSource)
			if layout == "uuid" {
				assert.Nil(t, old.NativeID)
			} else {
				require.NotNil(t, old.NativeID)
				assert.Equal(t, "asset-20261201000000-old", *old.NativeID)
				assert.Equal(t, "old-account", old.ArkAccount)
			}
			var matching int64
			require.NoError(t, db.Table(table).Scopes(inProject("default")).Count(&matching).Error)
			assert.EqualValues(t, 1, matching)
			require.NoError(t, db.Table(table).Scopes(inProject("other")).Count(&matching).Error)
			assert.Zero(t, matching)
			duplicate := resource{ID: common.GetUUID(), RequestKey: old.RequestKey}
			require.Error(t, db.Table(table).Create(&duplicate).Error)
		}
		native := "asset-20261207000000-00001"
		row := resource{ID: common.GetUUID(), NativeID: &native, RequestKey: "first"}
		require.NoError(t, db.Table(table).Create(&row).Error)
		row.ID, row.RequestKey = common.GetUUID(), "second"
		require.Error(t, db.Table(table).Create(&row).Error)
	}

	for range 2 {
		require.NoError(t, db.AutoMigrate(&resource{}, &signatureUse{}, &model.Token{}, &model.User{}, &model.Channel{}, &model.Ability{}))
	}
	const chID = 991735
	require.NoError(t, db.Where(model.Channel{Id: chID}).Assign(model.Channel{Status: common.ChannelStatusEnabled, Group: "default", Models: "seedance-2-5,doubao-seedance-2-5-260628"}).FirstOrCreate(&model.Channel{Id: chID}).Error)
	require.NoError(t, db.Where(model.Ability{Group: "default", Model: "seedance-2-5", ChannelId: chID}).FirstOrCreate(&model.Ability{Group: "default", Model: "seedance-2-5", ChannelId: chID, Enabled: true}).Error)
	require.NoError(t, db.Where(model.Ability{Group: "default", Model: "doubao-seedance-2-5-260628", ChannelId: chID}).FirstOrCreate(&model.Ability{Group: "default", Model: "doubao-seedance-2-5-260628", ChannelId: chID, Enabled: true}).Error)
	model.InitChannelCache()
	seed := strings.ReplaceAll(common.GetUUID(), "-", "")
	user := model.User{Username: "ark" + seed[:12], AffCode: seed[:5], Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default"}
	require.NoError(t, db.Create(&user).Error)
	token := model.Token{Key: seed + seed[:16], UserId: user.Id, Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true}
	require.NoError(t, db.Create(&token).Error)
	oldRedis := common.RedisEnabled
	common.RedisEnabled = false
	t.Cleanup(func() { common.RedisEnabled = oldRedis })
	groupID := "group-20261207172151-" + seed[:5]
	imageID := "asset-20261207172151-" + seed[:5]
	createGroupCount, createAssetCount, officialReads := 0, 0, 0
	refuseProof := mode == "verified"
	var seenList bool
	previewURL := "https://corp.tokenstack.cc/preview/test"
	assetStatus, assetErrorJSON := "Active", "null"
	api := &http.Client{Transport: assetRoundTripper(func(req *http.Request) (*http.Response, error) {
		writer := httptest.NewRecorder()
		var in map[string]any
		require.NoError(t, common.DecodeJson(req.Body, &in))
		switch action := req.URL.Query().Get("Action"); action {
		case "CreateAssetGroup", "CreateAsset":
			require.Equal(t, "corp.tokenstack.cc", req.Host)
			require.Equal(t, "Bearer opaque-provider-token", req.Header.Get("Authorization"))
			if action == "CreateAssetGroup" {
				createGroupCount++
				fmt.Fprintf(writer, `{"Result":{"Id":"%s"}}`, groupID)
			} else {
				createAssetCount++
				assert.Equal(t, groupID, in["GroupId"])
				fmt.Fprintf(writer, `{"Result":{"Id":"%s"}}`, imageID)
			}
		case "GetAssetGroup", "GetAsset", "ListAssets", "ListAssetGroups":
			if mode == "verified" {
				assert.Equal(t, "ark.cn-beijing.volcengineapi.com", req.Host)
				assert.True(t, strings.HasPrefix(req.Header.Get("Authorization"), "HMAC-SHA256 Credential=official-test-ak/"))
			} else {
				assert.Equal(t, "corp.tokenstack.cc", req.Host)
				assert.Equal(t, "Bearer opaque-provider-token", req.Header.Get("Authorization"))
			}
			officialReads++
			if refuseProof {
				writer.WriteHeader(404)
				return writer.Result(), nil
			}
			switch action {
			case "GetAssetGroup":
				fmt.Fprintf(writer, `{"Result":{"Id":"%s","GroupType":"AIGC","ProjectName":"internalproject"}}`, groupID)
			case "GetAsset":
				fmt.Fprintf(writer, `{"Result":{"Id":"%s","GroupId":"%s","AssetType":"Image","Status":%q,"URL":%q,"Private":"secret","Error":%s}}`, imageID, groupID, assetStatus, previewURL, assetErrorJSON)
			default:
				seenList = true
				assert.Equal(t, []any{groupID}, in["Filter"].(map[string]any)["GroupIds"])
				if action == "ListAssets" {
					fmt.Fprintf(writer, `{"Result":{"Items":[{"Id":"%s","GroupId":"%s","AssetType":"Image","Status":%q,"URL":%q,"Error":%s}],"TotalCount":1}}`, imageID, groupID, assetStatus, previewURL, assetErrorJSON)
				} else {
					fmt.Fprintf(writer, `{"Result":{"Items":[{"Id":"%s","GroupType":"AIGC"}],"TotalCount":1}}`, groupID)
				}
			}
		case "UpdateAssetGroup", "UpdateAsset":
			fmt.Fprintf(writer, `{"Result":{"Id":"%s"}}`, in["Id"])
		case "DeleteAssetGroup", "DeleteAsset":
			fmt.Fprint(writer, `{"Result":{}}`)
		default:
			t.Fatalf("unexpected action %s", action)
		}
		return writer.Result(), nil
	})}
	t.Setenv("MODELSPAN_ARK_ASSET_PROJECT", "internalproject")
	t.Setenv("MODELSPAN_ARK_ASSET_ACCESS_KEY_ID", "official-test-ak")
	t.Setenv("MODELSPAN_ARK_ASSET_CHANNEL", strconv.Itoa(chID))
	ark := configuredARK()
	ark.mode = mode
	ark.sk = "official-test-sk"
	t.Setenv("MODELSPAN_ARK_ASSET_MODE", mode)
	if mode == "relay" {
		t.Setenv("MODELSPAN_ARK_ASSET_ACCESS_KEY_ID", "")
		ark.ak, ark.sk = "", ""
	}
	ark.client = api
	ch := assetChannel{chID, providerTokenStack, tokenStackPlugin, digest("opaque-provider-token"), tokenStackClient{"https://corp.tokenstack.cc", "opaque-provider-token", api}}
	lib := library{db, []int{chID}, func(int) (assetChannel, error) { return ch, nil }}
	engine := gin.New()
	engine.POST("/", lib.authenticateARK, arkGuard, middleware.TokenAuth(), finishARKGuard, ark.handler(lib))
	engine.POST("/video", middleware.TokenAuth(), lib.prepareVideo, func(c *gin.Context) {
		pin, pinned, _ := service.GetChannelConstraints(c).ResolvedPin()
		assert.True(t, pinned)
		assert.Equal(t, chID, pin.ChannelId)
		assert.NotEmpty(t, c.GetHeader(checkedStackImages))
		c.JSON(200, gin.H{})
	})
	engine.POST("/credentials", middleware.TokenAuth(), issueSDKPair)
	request := func(path, body, key string) *http.Request {
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer sk-"+token.Key)
		if key != "" {
			r.Header.Set("Idempotency-Key", key)
		}
		return r
	}
	serve := func(req *http.Request) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, req)
		return w
	}
	path := func(action string) string { return "/?Action=" + action + "&Version=" + arkVersion }
	// A direct official library must never create an asset for a channel
	// using a different service, even if that channel supports the model.
	wrong := ark
	wrong.mode = "direct"
	guard := gin.New()
	guard.POST("/", middleware.TokenAuth(), wrong.handler(lib))
	denied := httptest.NewRecorder()
	guard.ServeHTTP(denied, request(path("CreateAssetGroup"), `{"Name":"wrong-pair"}`, ""))
	require.Equal(t, 503, denied.Code)
	assert.NotContains(t, denied.Body.String(), "tokenstack")
	assert.Zero(t, createGroupCount)
	createBody := `{"Name":"library"}`
	resp := serve(request(path("CreateAssetGroup"), createBody, "group1"))
	if mode == "verified" {
		require.Equal(t, 503, resp.Code, resp.Body.String())
		refuseProof = false
		resp = serve(request(path("CreateAssetGroup"), createBody, "group1"))
	}
	require.Equal(t, 200, resp.Code, resp.Body.String())
	assert.Contains(t, resp.Body.String(), groupID)
	assert.Equal(t, 1, createGroupCount)
	const customerURL = "https://example.com/cat.png?version=1&size=full"
	addBody := fmt.Sprintf(`{"GroupId":"%s","URL":%q,"AssetType":"Image","Name":"cat"}`, groupID, customerURL)
	resp = serve(request(path("CreateAsset"), addBody, "asset1"))
	require.Equal(t, 200, resp.Code, resp.Body.String())
	assert.Contains(t, resp.Body.String(), imageID)
	assert.Equal(t, 1, createAssetCount)
	lookup := fmt.Sprintf(`{"Id":"%s"}`, imageID)
	resp = serve(request(path("GetAsset"), lookup, ""))
	require.Equal(t, 200, resp.Code)
	assert.NotContains(t, resp.Body.String(), "tokenstack")
	assert.NotContains(t, resp.Body.String(), "internalproject")
	media := fmt.Sprintf(`{"model":"doubao-seedance-2-5-260628","content":[{"type":"image_url","image_url":{"url":"asset://%s"},"role":"reference_image"}]}`, imageID)
	require.Equal(t, 200, serve(request("/video", media, "")).Code)
	chk := serve(request(path("ListAssets"), `{"PageNumber":1,"PageSize":10,"Filter":{"GroupIds":["group-20261206000000-other"]}}`, ""))
	require.Equal(t, 200, chk.Code)
	assert.False(t, seenList)
	require.Equal(t, 400, serve(request(path("ListAssets"), `{"Filter":{"GroupType":"AIGC","groupids":["group-20261206000000-other"]}}`, "")).Code)
	assert.Contains(t, chk.Body.String(), `"Items":[]`)
	require.NoError(t, db.Model(&resource{}).Where("native_id = ?", imageID).Updates(map[string]any{"status": "processing", "upstream_uri": ""}).Error)
	require.Equal(t, 200, serve(request(path("ListAssets"), `{"PageNumber":1,"PageSize":10,"Filter":{}}`, "")).Code)
	assert.True(t, seenList)
	var wantProcessingError *arkProcessingError
	checkPreview := func(want string) {
		t.Helper()
		detail := serve(request(path("GetAsset"), lookup, ""))
		require.Equal(t, 200, detail.Code, detail.Body.String())
		var result struct{ Result arkItem }
		require.NoError(t, json.Unmarshal(detail.Body.Bytes(), &result))
		assert.Equal(t, want, result.Result.URL)
		assert.Equal(t, assetStatus, result.Result.Status)
		assert.Equal(t, wantProcessingError, result.Result.Error)
		assert.NotContains(t, detail.Body.String(), "tokenstack")
		list := serve(request(path("ListAssets"), `{"PageNumber":1,"PageSize":10,"Filter":{}}`, ""))
		require.Equal(t, 200, list.Code, list.Body.String())
		var page struct{ Result arkResult }
		require.NoError(t, json.Unmarshal(list.Body.Bytes(), &page))
		require.Len(t, page.Result.Items, 1)
		assert.Equal(t, want, page.Result.Items[0].URL)
		assert.Equal(t, assetStatus, page.Result.Items[0].Status)
		assert.Equal(t, wantProcessingError, page.Result.Items[0].Error)
		assert.NotContains(t, list.Body.String(), "tokenstack")
	}
	checkPreview(customerURL)
	previewURL = ""
	checkPreview(customerURL)
	previewURL = "https://ark-asset.cn-beijing.volcengine.com/preview"
	checkPreview(previewURL)
	previewURL = ""
	assetStatus = "Failed"
	for _, tc := range []struct {
		raw  string
		want arkProcessingError
	}{
		{`{"Code":"InvalidParameter.WidthTooLarge","Message":"tokenstack private width diagnostic"}`, arkProcessingError{"InvalidParameter.WidthTooLarge", "The image width must not exceed 6000 pixels."}},
		{`{"Code":"InvalidParameter.DownloadFailed","Message":"https://corp.tokenstack.cc/download?credential=secret"}`, arkProcessingError{"InvalidParameter.DownloadFailed", "The media could not be downloaded. Use a publicly accessible direct URL and register the asset again."}},
		{`{"Code":"InvalidParameter.tokenstack.private","Message":"internal detail"}`, arkProcessingError{"AssetProcessingFailed", "The asset could not be processed"}},
	} {
		assetErrorJSON, wantProcessingError = tc.raw, &tc.want
		checkPreview("")
	}
	assetStatus, assetErrorJSON, wantProcessingError = "Active", "null", nil
	for _, source := range []string{"https://corp.tokenstack.cc/media/audio.mp3", "https://cdn.ruty.ai/preview.png"} {
		require.NoError(t, db.Model(&resource{}).Where("native_id = ?", imageID).UpdateColumn("source_url", source).Error)
		checkPreview("")
	}
	// A customer asset created before source URLs were stored must not gain
	// an unverified preview from the provider, even if the URL looks public.
	require.NoError(t, db.Model(&resource{}).Where("native_id = ?", imageID).UpdateColumn("source_url", nil).Error)
	previewURL = "https://cdn.example.net/unrelated.png"
	checkPreview("")
	previewURL = customerURL
	checkPreview(customerURL)
	previewURL = ""
	checkPreview(customerURL)
	// Old rows can also recover the source through an exact idempotent replay.
	require.NoError(t, db.Model(&resource{}).Where("native_id = ?", imageID).UpdateColumn("source_url", nil).Error)
	mismatch := strings.Replace(addBody, customerURL, "https://cdn.example.net/unrelated.png", 1)
	require.Equal(t, 409, serve(request(path("CreateAsset"), mismatch, "asset1")).Code)
	checkPreview("")
	replay := serve(request(path("CreateAsset"), addBody, "asset1"))
	require.Equal(t, 200, replay.Code, replay.Body.String())
	assert.Contains(t, replay.Body.String(), imageID)
	assert.Equal(t, 1, createAssetCount)
	checkPreview(customerURL)
	require.Equal(t, 200, serve(request("/video", media, "")).Code)
	listGroup := serve(request(path("ListAssetGroups"), `{"PageNumber":1,"PageSize":10,"Filter":{"GroupType":"AIGC"}}`, ""))
	require.Equal(t, 200, listGroup.Code)
	assert.Contains(t, listGroup.Body.String(), groupID)
	other := model.User{Username: "arkother" + seed[:9], AffCode: seed[8:14], Status: common.UserStatusEnabled, Group: "default"}
	require.NoError(t, db.Create(&other).Error)
	otherKey := model.Token{Key: common.GetUUID(), UserId: other.Id, Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true}
	otherKey.Key = strings.ReplaceAll(otherKey.Key, "-", "")
	require.NoError(t, db.Create(&otherKey).Error)
	for _, route := range []string{path("GetAsset"), path("DeleteAsset"), "/video"} {
		b := lookup
		if route == "/video" {
			b = media
		}
		req := request(route, b, "")
		req.Header.Set("Authorization", "Bearer sk-"+otherKey.Key)
		require.Equal(t, 404, serve(req).Code)
	}
	// An independent SDK-compatible signature must be accepted by the actual
	// Action route. Expiry, body substitution, replays and revoked parent keys fail.
	resp = serve(request("/credentials", "{}", ""))
	require.Equal(t, 200, resp.Code)
	var credentials map[string]string
	require.NoError(t, common.Unmarshal(resp.Body.Bytes(), &credentials))
	ak, sk := sdkPair(&token)
	assert.Equal(t, ak, credentials["AccessKeyId"])
	assert.Equal(t, sk, credentials["SecretAccessKey"])
	assert.NotContains(t, resp.Body.String(), token.Key)
	edit := fmt.Sprintf(`{"Id":"%s","Name":"new"}`, imageID)
	r := request(path("UpdateAsset"), edit, "")
	require.NoError(t, signOfficial(r, []byte(edit), ak, sk))
	headers := r.Header.Clone()
	require.Equal(t, 200, serve(r).Code)
	r = request(path("UpdateAsset"), edit, "")
	r.Header = headers.Clone()
	resp = serve(r)
	require.Equal(t, 409, resp.Code)
	r = request(path("UpdateAsset"), strings.ReplaceAll(edit, "new", "other"), "")
	r.Header = headers.Clone()
	require.Equal(t, 401, serve(r).Code)
	r = request(path("UpdateAsset"), edit, "")
	r.Header = headers.Clone()
	r.Header.Set("X-Date", "20240101T000000Z")
	require.Equal(t, 401, serve(r).Code)
	for _, row := range []struct{ action, id string }{{"UpdateAssetGroup", groupID}, {"DeleteAsset", imageID}, {"DeleteAssetGroup", groupID}} {
		b := fmt.Sprintf(`{"Id":"%s"}`, row.id)
		if row.action == "UpdateAssetGroup" {
			b = fmt.Sprintf(`{"Id":"%s","Name":"updated"}`, row.id)
		}
		resp = serve(request(path(row.action), b, ""))
		require.Equal(t, 200, resp.Code)
	}
	require.Equal(t, 404, serve(request(path("GetAsset"), lookup, "")).Code)
	require.NoError(t, db.Model(&token).Update("status", common.TokenStatusDisabled).Error)
	r = request(path("GetAsset"), lookup, "")
	require.NoError(t, signOfficial(r, []byte(lookup), ak, sk))
	resp = serve(r)
	require.Equal(t, 401, resp.Code)
	assert.Contains(t, resp.Body.String(), "ResponseMetadata")
	assert.GreaterOrEqual(t, officialReads, 5)
	// Direct generation keys rotate independently of the official project
	// credential that proves ownership. Public references keep the channel pin.
	record := resource{ID: common.GetUUID(), OwnerID: user.Id, Kind: "ark_image", ChannelID: chID, Provider: providerArk, ArkAccount: ark.account(), AccountHash: digest("old-video-key"), NativeID: &imageID, RequestKey: digest(token.Key + "direct")}
	require.NoError(t, db.Create(&record).Error)
	direct := assetChannel{id: chID, provider: providerArk, pluginKey: tokenStackPlugin, accountHash: digest("new-video-key")}
	assert.True(t, direct.matches(record))
	var found resource
	require.NoError(t, ark.resources(db, user.Id, direct).Where("native_id = ?", imageID).Take(&found).Error)
	assert.Equal(t, record.ID, found.ID)
	require.NoError(t, db.Delete(&record).Error)
}

// This vector was generated independently with volcengine 1.0.231's
// volcengine.auth.SignerV4.sign_only, including an explicit SDK host header.
func TestArkOfficialSDKSignature(t *testing.T) {
	body := []byte(`{"Name":"sdk-vector"}`)
	r := httptest.NewRequest("POST", "https://gateway.example.com/?Action=CreateAssetGroup&Version=2024-01-01", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Date", "20261207T000000Z")
	r.Header.Set("X-Content-Sha256", "1d72d72cf5d10090daa4950931c1641a5f33b2aa16c75f73bf294425b0a8daad")
	sig, err := arkSignature(r, body, strings.Split("content-type;host;x-content-sha256;x-date", ";"), "official-sdk-test-secret")
	require.NoError(t, err)
	assert.Equal(t, "e61e7cd23aa5577a5c82e7b50762c4a74df7ca37c8c6f25aae658775c8b2ec4f", fmt.Sprintf("%x", sig))
}
