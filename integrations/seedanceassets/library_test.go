package seedanceassets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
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
		require.NoError(t, db.Create(&model.Channel{Id: id, Status: common.ChannelStatusEnabled, Group: "default", Models: "seedance-2-5"}).Error)
		require.NoError(t, db.Create(&model.Ability{Group: "default", Model: "seedance-2-5", ChannelId: id, Enabled: true}).Error)
	}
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
	engine.POST("/v1/videos", lib.prepareVideo, func(c *gin.Context) {
		var body map[string]any
		require.NoError(t, common.UnmarshalBodyReusable(c, &body))
		pin, _, _ := service.GetChannelConstraints(c).ResolvedPin()
		c.JSON(http.StatusOK, gin.H{"channel": pin.ChannelId, "body": body,
			"legacy_marker": c.GetHeader(checkedImagesHeader), "new_marker": c.GetHeader(checkedStackImages)})
	})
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

	source, err := os.ReadFile("../tokenstack/plugin.js")
	require.NoError(t, err)
	plugin, err := pluginkit.CompilePlugin(string(source), pluginkit.Options{})
	require.NoError(t, err)
	var preflight struct {
		Body   map[string]any
		Marker string `json:"new_marker"`
	}
	require.NoError(t, common.Unmarshal(newVideo.Body.Bytes(), &preflight))
	driverCtx := map[string]any{"model": "seedance-2-5", "baseUrl": "https://corp.tokenstack.cc", "apiKey": "stack-credential",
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
	assert.Equal(t, map[string]any{"tokens": 108900.0, "resolution": "720p"}, usage)
	var remote map[string]any
	require.NoError(t, common.UnmarshalJsonStr(`{"status":"succeeded","volc_task_id":"cgt-private","usage":{"total_tokens":108000},"content":{"video_url":"https://ark-acg-cn-beijing.tos-cn-beijing.volces.com/path.mp4?signature=private"}}`, &remote))
	require.NoError(t, plugin.Engine.CallJSONInto(ctx, &usage, "extractUsageOnComplete", nil, nil, remote))
	assert.Equal(t, 108000.0, usage["tokens"])
	var video map[string]any
	require.NoError(t, plugin.Engine.CallPathInto(ctx, &video, "protocols", []string{"openai_video", "render"}, nil,
		map[string]any{"task_id": "task_public", "status": "SUCCESS", "data": remote}))
	assert.Equal(t, map[string]any{"video_url": "/v1/videos/task_public/content"}, video)

	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	common.SetContextKey(c, constant.ContextKeyChannelId, 15)
	common.SetContextKey(c, constant.ContextKeyChannelSetting, kitdto.ChannelSettings{TaskPluginKey: tokenStackPlugin})
	LimitVideoSubmitRetries(c)
	assert.True(t, service.GetChannelConstraints(c).SuppressesRetry())
}
