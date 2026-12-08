package router

import (
	"fmt"
	"github.com/QuantumNous/new-api/integrations/arkvideo"
	"github.com/QuantumNous/new-api/relay"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/billing_setting"
	"github.com/QuantumNous/new-api/setting/config"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/plugins"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetOpenAIVideoRouteRendersJimengTask(t *testing.T) {
	gin.SetMode(gin.TestMode)

	previousDB := model.DB
	previousDatabaseType := common.MainDatabaseType()
	previousLogDatabaseType := common.LogDatabaseType()
	previousSQLitePath := common.SQLitePath
	previousMasterNode := common.IsMasterNode
	previousRedisEnabled := common.RedisEnabled
	common.SQLitePath = t.TempDir() + "/router-video.db"
	common.IsMasterNode = false
	common.RedisEnabled = false
	t.Setenv("SQL_DSN", "")
	require.NoError(t, model.InitDB())
	database := model.DB
	require.NoError(t, database.AutoMigrate(&model.User{}, &model.Token{}, &model.Channel{}, &model.Task{}))
	t.Cleanup(func() {
		sqlDB, closeErr := database.DB()
		require.NoError(t, closeErr)
		require.NoError(t, sqlDB.Close())
		model.DB = previousDB
		common.SetDatabaseTypes(previousDatabaseType, previousLogDatabaseType)
		common.SQLitePath = previousSQLitePath
		common.IsMasterNode = previousMasterNode
		common.RedisEnabled = previousRedisEnabled
	})

	require.NoError(t, database.Create(&model.User{
		Id:          91,
		Username:    "jimeng-fetch-user",
		Role:        common.RoleCommonUser,
		Status:      common.UserStatusEnabled,
		Quota:       100,
		Group:       "default",
		AuthVersion: 1,
	}).Error)
	require.NoError(t, database.Create(&model.Token{
		Id:             1,
		UserId:         91,
		Key:            "jimengfetch",
		Status:         common.TokenStatusEnabled,
		Name:           "jimeng fetch",
		ExpiredTime:    -1,
		UnlimitedQuota: true,
	}).Error)
	require.NoError(t, database.Create(&model.Channel{
		Id:     17,
		Type:   constant.ChannelTypeJimeng,
		Key:    "unused",
		Status: common.ChannelStatusEnabled,
		Name:   "jimeng fetch",
		Models: "jimeng_vgfm_t2v_l20",
		Group:  "default",
	}).Error)

	task := &model.Task{
		CreatedAt: 1710000000,
		UpdatedAt: 1710000060,
		TaskID:    "task_jimeng_public",
		Platform:  constant.TaskPlatform("jimeng"),
		UserId:    91,
		Group:     "default",
		ChannelId: 17,
		Status:    model.TaskStatusSuccess,
		Progress:  "100%",
		PrivateData: model.TaskPrivateData{
			ResultURL: "data:video/mp4;base64,ZGF0YQ==",
		},
	}
	task.SetData(map[string]any{
		"code": 10000,
		"data": map[string]any{
			"status":    "done",
			"task_id":   "jimeng-private-1",
			"video_url": "https://cdn.example/video.mp4",
		},
		"message": "success",
	})
	require.NoError(t, database.Create(task).Error)

	engine := gin.New()
	SetVideoRouter(engine)
	SetTaskPluginProtocolRouter(engine)
	request := httptest.NewRequest(http.MethodGet, "/v1/videos/task_jimeng_public", nil)
	request.Header.Set("Authorization", "Bearer sk-jimengfetch")
	recorder := httptest.NewRecorder()

	engine.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	var response struct {
		ID          string `json:"id"`
		Object      string `json:"object"`
		Status      string `json:"status"`
		Progress    int    `json:"progress"`
		CreatedAt   int64  `json:"created_at"`
		CompletedAt int64  `json:"completed_at"`
	}
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
	assert.Equal(t, "task_jimeng_public", response.ID)
	assert.Equal(t, "video", response.Object)
	assert.Equal(t, "completed", response.Status)
	assert.Equal(t, 100, response.Progress)
	assert.Equal(t, int64(1710000000), response.CreatedAt)
	assert.Equal(t, int64(1710000060), response.CompletedAt)
	assert.NotContains(t, recorder.Body.String(), "cdn.example")
	assert.NotContains(t, recorder.Body.String(), "jimeng-private-1")

	for _, testCase := range []struct {
		name          string
		authorization string
		query         string
		wantStatus    int
	}{
		{name: "missing credential rejected", wantStatus: http.StatusUnauthorized},
		{name: "access rejected", query: "?access=not-a-video-credential", wantStatus: http.StatusUnauthorized},
		{name: "bearer accepted", authorization: "Bearer sk-jimengfetch", wantStatus: http.StatusOK},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			request := httptest.NewRequest(
				http.MethodGet,
				"/v1/videos/task_jimeng_public/content"+testCase.query,
				nil,
			)
			if testCase.authorization != "" {
				request.Header.Set("Authorization", testCase.authorization)
			}
			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, request)
			assert.Equal(t, testCase.wantStatus, recorder.Code, recorder.Body.String())
			if testCase.wantStatus == http.StatusOK {
				assert.Equal(t, "data", recorder.Body.String())
			}
		})
	}
}

func TestGetOpenAIVideoRouteHandsNativeXAITaskToPluginQuery(t *testing.T) {
	setupRelayRouterTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.Channel{}, &model.Task{}))
	require.NoError(t, model.DB.Create(&model.User{Id: 92, Username: "xai-fetch-user", Status: common.UserStatusEnabled, Group: "default", Quota: 100}).Error)
	require.NoError(t, model.DB.Create(&model.Token{UserId: 92, Key: "xaifetch", Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true}).Error)
	for taskID, requestPath := range map[string]string{"task_xai_native": "/v1/videos/generations", "task_xai_pinned": "/xai/v1/videos/generations", "task_xai_openai": "/v1/videos"} {
		task := &model.Task{
			CreatedAt:  1710000000,
			UpdatedAt:  1710000060,
			TaskID:     taskID,
			Platform:   constant.TaskPlatform("xai"),
			UserId:     92,
			Group:      "default",
			Status:     model.TaskStatusSuccess,
			Progress:   "100%",
			Properties: model.Properties{OriginModelName: "grok-imagine-video"},
			PrivateData: model.TaskPrivateData{
				UpstreamTaskID: "xai-private-1",
				Execution: &model.TaskExecutionSnapshot{
					RequestPath: requestPath,
					TaskPlugin:  &model.TaskPluginSnapshot{Key: "xai"},
				},
			},
		}
		task.SetData(map[string]any{
			"request_id": "xai-private-1",
			"status":     "done",
			"model":      "grok-imagine-video",
			"video":      map[string]any{"url": "https://cdn.example/xai.mp4", "duration": 8},
		})
		require.NoError(t, model.DB.Create(task).Error)
	}

	engine := gin.New()
	SetVideoRouter(engine)
	SetTaskPluginProtocolRouter(engine)
	source, err := plugins.Source("xai")
	require.NoError(t, err)
	registry := jsplugin.NewRegistry()
	_, err = registry.RegisterFactory(source, jsplugin.Options{Key: "xai"})
	require.NoError(t, err)
	require.NoError(t, registry.SetGenerationPreparer(newPluginGenerationBuilder(engine.Routes(), nil, productionPluginRouteHandlers).prepare))
	require.Empty(t, registry.RoutingErrors())
	previousRegistry := defaultPluginDispatcher.registry
	defaultPluginDispatcher.registry = registry
	t.Cleanup(func() { defaultPluginDispatcher.registry = previousRegistry })

	for _, testCase := range []struct {
		taskID     string
		wantStatus string
		wantObject any
	}{
		// Submitted on the xAI route: xAI's own query response.
		{taskID: "task_xai_native", wantStatus: "done"},
		// The same under /xai.
		{taskID: "task_xai_pinned", wantStatus: "done"},
		// Submitted through POST /v1/videos: the OpenAI video object.
		{taskID: "task_xai_openai", wantStatus: "completed", wantObject: "video"},
	} {
		t.Run(testCase.taskID, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/v1/videos/"+testCase.taskID, nil)
			request.Header.Set("Authorization", "Bearer sk-xaifetch")
			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, request)

			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			var response map[string]any
			require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
			assert.Equal(t, testCase.wantStatus, response["status"])
			assert.Equal(t, testCase.wantObject, response["object"])
			assert.NotContains(t, recorder.Body.String(), "xai-private-1")
		})
	}
}

// Exercise the real task submit/settle pipeline against a local provider, with
// a second eligible account available when the customer upgrades their draft.
func TestModelSpanDraftToFinalThroughPublicVideoAPIs(t *testing.T) {
	h := newRelayHarness(t)
	source, err := os.ReadFile("../integrations/tokenstack/plugin.js")
	require.NoError(t, err)
	registerRelayPlugin(t, string(source))
	oldExpr, err := common.Marshal(billing_setting.GetPluginBillingExprCopy())
	require.NoError(t, err)
	setExpr := func(value string) {
		require.NoError(t, config.UpdateConfigFromMap(config.GlobalConfig.Get("billing_setting"), map[string]string{"plugin_billing_expr": value}))
	}
	prices, err := common.Marshal(map[string]string{"seedance-metered::seedance-2-5": `u("resolution") == "480p" ? tier("sample", u("tokens") / 1000000) : tier("final", u("tokens") * 2 / 1000000)`})
	require.NoError(t, err)
	setExpr(string(prices))
	t.Cleanup(func() { setExpr(string(oldExpr)) })
	previousAdaptor := service.GetTaskAdaptorFunc
	service.GetTaskAdaptorFunc = func(p constant.TaskPlatform) service.TaskPollingAdaptor { return relay.GetTaskAdaptor(p) }
	t.Cleanup(func() { service.GetTaskAdaptorFunc = previousAdaptor })
	engine := gin.New()
	engine.Use(func(c *gin.Context) { defer common.CleanupBodyStorage(c); c.Next() })
	require.NoError(t, model.DB.AutoMigrate(&model.SystemTask{}))
	require.NoError(t, arkvideo.Migrate(model.DB))
	require.NoError(t, setArkVideoRouter(engine))
	SetTaskPluginProtocolRouter(engine)
	type ack struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	send := func(method, path, payload, key string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(payload))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		r := httptest.NewRecorder()
		engine.ServeHTTP(r, req)
		return r
	}
	call := func(method, path, payload string) ack {
		r := send(method, path, payload, relayTestToken)
		require.Equal(t, http.StatusOK, r.Code, r.Body.String())
		var v ack
		require.NoError(t, common.Unmarshal(r.Body.Bytes(), &v))
		return v
	}
	for i, tc := range []struct {
		protocol   string
		resolution string
		tokens     int
	}{
		{arkvideo.Path, "1080p", 196425},
		{arkvideo.Path, "4k", 785700},
		{"/v1/videos", "1080p", 196425},
	} {
		protocol := tc.protocol
		h.upstream.reset()
		original := h.pluginChannel("seedance-metered", "first-account")
		original.Models = "seedance-2-5"
		h.install(t, original)
		draftID := fmt.Sprintf("cgt-20261207120000-draft%d", i)
		finalID := fmt.Sprintf("cgt-20261207120000-final%d", i)
		h.upstream.respond = func(w http.ResponseWriter, _ int, request capturedRequest) {
			w.Header().Set("Content-Type", "application/json")
			assert.Equal(t, "Bearer first-account", request.Header.Get("Authorization"))
			isFinal := strings.Contains(request.Body, "draft_task") || strings.HasSuffix(request.URL, "/private-final")
			id, private, r := "", "", ""
			if isFinal {
				id, private, r = finalID, "private-final", tc.resolution
			} else {
				id, private, r = draftID, "private-draft", "480p"
			}
			if request.Method == http.MethodPost {
				var body map[string]any
				require.NoError(t, common.UnmarshalJsonStr(request.Body, &body))
				assert.Equal(t, r, body["resolution"])
				if isFinal {
					assert.Contains(t, request.Body, draftID)
					assert.NotContains(t, request.Body, "task_")
					assert.NotContains(t, body, "duration")
					if protocol == arkvideo.Path {
						assert.Equal(t, true, body["return_last_frame"])
						assert.Equal(t, true, body["watermark"])
						assert.Equal(t, "mp4", body["output_format"])
					}
				} else {
					assert.Equal(t, true, body["draft"])
				}
				_, _ = fmt.Fprintf(w, `{"id":"%s","volc_task_id":"%s"}`, private, id)
				return
			}
			_, _ = fmt.Fprintf(w, `{"id":"%s","volc_task_id":"%s","model":"doubao-seedance-2-5-260628","status":"succeeded","draft":%t,"resolution":"%s","duration":4,"usage":{"total_tokens":1000,"completion_tokens":1000},"content":{"video_url":"https://ark-acg-cn-beijing.tos-cn-beijing.volces.com/official/%s.mp4"}}`, id, id, !isFinal, r, id)
		}
		poll := func(action string, official string) model.Task {
			var job model.Task
			q := model.DB.Where("user_id = ? AND channel_id = ? AND action = ?", h.userID, original.Id, action).Order("id DESC")
			require.NoError(t, q.First(&job).Error)
			upID := job.GetUpstreamTaskID()
			require.NoError(t, service.UpdateVideoTasks(t.Context(), job.Platform, map[int][]string{original.Id: {upID}}, map[string]*model.Task{upID: &job}))
			require.NoError(t, model.DB.First(&job, job.ID).Error)
			require.Equal(t, model.TaskStatus(model.TaskStatusSuccess), job.Status, job.FailReason)
			require.Equal(t, official, arkvideo.OfficialTaskID(&job))
			return job
		}
		first := call(http.MethodPost, protocol, `{"model":"seedance-2-5","content":[{"type":"text","text":"A bird"}],"duration":4,"resolution":"480p","draft":true}`)
		draft := poll("draft", draftID)
		if protocol == arkvideo.Path {
			assert.Equal(t, draftID, first.ID)
		} else {
			assert.Equal(t, draft.TaskID, first.ID)
		}
		high := int64(100)
		other := h.pluginChannel("seedance-metered", "different-account")
		other.Priority = &high
		other.Models = "seedance-2-5"
		require.NoError(t, other.Insert())
		model.InitChannelCache()
		finalBody := map[string]any{
			"model":   "seedance-2-5",
			"content": []any{map[string]any{"type": "draft_task", "draft_task": map[string]string{"id": first.ID}}},
		}
		if protocol == arkvideo.Path {
			for _, invalid := range []string{"", "720p"} {
				if invalid != "" {
					finalBody["resolution"] = invalid
				}
				payload, err := common.Marshal(finalBody)
				require.NoError(t, err)
				resp := send(http.MethodPost, protocol, string(payload), relayTestToken)
				require.Equal(t, http.StatusBadRequest, resp.Code)
				assert.JSONEq(t, `{"error":{"code":"InvalidParameter","message":"When using draft_task, set resolution to 1080p or 4k."}}`, resp.Body.String())
			}
			finalBody["draft"] = false
			finalBody["resolution"] = tc.resolution
			finalBody["return_last_frame"] = true
			finalBody["watermark"] = true
			finalBody["output_format"] = "mp4"
		}
		payload, err := common.Marshal(finalBody)
		require.NoError(t, err)
		second := call(http.MethodPost, protocol, string(payload))
		final := poll("draft_final", finalID)
		result := call(http.MethodGet, protocol+"/"+second.ID, "")
		if protocol == arkvideo.Path {
			assert.Equal(t, finalID, second.ID)
			assert.Equal(t, "succeeded", result.Status)
		} else {
			assert.Equal(t, final.TaskID, second.ID)
			assert.Equal(t, "completed", result.Status)
		}
		assert.Equal(t, original.Id, final.ChannelId)
		require.NotNil(t, final.PrivateData.BillingContext)
		require.NotNil(t, final.PrivateData.BillingContext.TieredSnapshot)
		facts := final.PrivateData.BillingContext.TieredSnapshot.UsageFacts
		assert.Equal(t, tc.resolution, facts["resolution"])
		assert.EqualValues(t, tc.tokens, facts["tokens"], "the 4s final inherits its owned draft duration")
		assert.Positive(t, draft.Quota)
		assert.Equal(t, 2*draft.Quota, final.Quota)
		var submits int
		for _, r := range h.upstream.captured() {
			if r.Method == http.MethodPost {
				submits++
			}
		}
		assert.Equal(t, 2, submits)
	}

	t.Run("variants route by official ID and customer alias", func(t *testing.T) {
		server := httptest.NewServer(engine)
		t.Cleanup(server.Close)
		for key, path := range map[string]string{"doubao": "../plugins/tasks/doubao/plugin.js", "ruty-video": "../integrations/ruty/plugin.js"} {
			if _, installed := jsplugin.DefaultRegistry.Get(key); !installed {
				source, err := os.ReadFile(path)
				require.NoError(t, err)
				registerRelayPlugin(t, string(source))
			}
		}
		for i, id := range []string{"doubao-seedance-2-0-fast-260128", "doubao-seedance-2-0-mini-260615", "doubao-seedance-2-5-flash-261115"} {
			short := arkvideo.ModelFamily(id)
			require.NotEmpty(t, short)
			channel := h.pluginChannel("seedance-metered", "variant-account")
			channel.Models = short + "," + id
			channel.ModelMapping = common.GetPointer(fmt.Sprintf(`{%q:%q}`, short, id))
			h.install(t, channel)
			library := h.pluginChannel("seedance-metered", "library-account")
			library.Models = "seedance-2-5"
			require.NoError(t, library.Insert())
			model.InitChannelCache()
			t.Setenv("MODELSPAN_TOKENSTACK_ASSET_CHANNEL", fmt.Sprint(library.Id))
			const price = `u("tokens") / 1000000`
			require.NoError(t, model.ValidateModelPricing(id, model.PricingValues{
				billing_setting.PluginBillingExprOption: map[string]any{"seedance-metered": price},
			}))
			setExpr(fmt.Sprintf(`{%q:%q}`, "seedance-metered::"+id, price))
			h.upstream.reset()
			empty := fmt.Sprintf(`{"model":%q,"prompt":"","seconds":4,"resolution":"480p"}`, short)
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/v1/videos", strings.NewReader(empty))
			require.NoError(t, err)
			req.Header.Set("Authorization", "Bearer "+relayTestToken)
			req.Header.Set("Content-Type", "application/json")
			response, err := server.Client().Do(req)
			require.NoError(t, err)
			var problem struct {
				Error struct{ Type, Code, Message string }
			}
			require.NoError(t, common.DecodeJson(response.Body, &problem))
			require.NoError(t, response.Body.Close())
			assert.Equal(t, http.StatusBadRequest, response.StatusCode)
			assert.Equal(t, "invalid_request_error", problem.Error.Type)
			assert.Equal(t, "invalid_parameter", problem.Error.Code)
			assert.Equal(t, "Use a non-empty video prompt of at most 4000 characters", problem.Error.Message)
			assert.Empty(t, h.upstream.captured())
			cgt := fmt.Sprintf("cgt-20261207120001-variant%d", i)
			const image = "https://media.example.org/ref.png"
			h.upstream.respond = func(w http.ResponseWriter, _ int, req capturedRequest) {
				w.Header().Set("Content-Type", "application/json")
				assert.Equal(t, "Bearer variant-account", req.Header.Get("Authorization"))
				var body struct {
					Model   string
					Content []struct {
						Image struct{ URL string } `json:"image_url"`
					}
				}
				if !assert.NoError(t, common.UnmarshalJsonStr(req.Body, &body)) || !assert.Equal(t, id, body.Model) || !assert.NotEmpty(t, body.Content) {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				last := body.Content[len(body.Content)-1]
				if strings.Contains(req.Body, "Text only") {
					assert.Len(t, body.Content, 1)
					assert.Empty(t, last.Image.URL)
				} else {
					assert.Equal(t, image, last.Image.URL)
				}
				_, _ = fmt.Fprintf(w, `{"id":%q}`, cgt)
			}
			ark := fmt.Sprintf(`{"model":%q,"content":[{"type":"image_url","role":"reference_image","image_url":{"url":%q}}],"duration":4,"resolution":"480p"}`, id, image)
			r := send(http.MethodPost, arkvideo.Path, ark, relayTestToken)
			require.Equal(t, http.StatusOK, r.Code, r.Body.String())
			assert.JSONEq(t, fmt.Sprintf(`{"id":%q}`, cgt), r.Body.String())
			general := fmt.Sprintf(`{"model":%q,"prompt":"Moving leaf","image_urls":[%q],"seconds":4,"resolution":"480p"}`, short, image)
			r = send(http.MethodPost, "/v1/videos", general, relayTestToken)
			require.Equal(t, http.StatusOK, r.Code, r.Body.String())
			var receipt ack
			require.NoError(t, common.Unmarshal(r.Body.Bytes(), &receipt))
			assert.True(t, strings.HasPrefix(receipt.ID, "task_"), receipt.ID)
			if short == "seedance-2-0-mini" {
				textOnly := fmt.Sprintf(`{"model":%q,"prompt":"Text only","seconds":4,"resolution":"480p"}`, short)
				r = send(http.MethodPost, "/v1/videos", textOnly, relayTestToken)
				require.Equal(t, http.StatusOK, r.Code, r.Body.String())
			}
		}
	})

	t.Run("same family versions retain separate targets and permissions", func(t *testing.T) {
		const old = "doubao-seedance-2-5-270101"
		const current = "doubao-seedance-2-5-270202"
		const draftID = "cgt-20270101120000-owned"
		const videoID = "cgt-20270202120000-new"
		const remappedID = "cgt-20270202120001-moved"
		const scopedKey = "currentversiontoken"
		const price = `tier("video", u("tokens") / 1000000)`
		prices, err := common.Marshal(map[string]string{"seedance-metered::" + old: price, "seedance-metered::" + current: price})
		require.NoError(t, err)
		setExpr(string(prices))
		channel := h.pluginChannel("seedance-metered", "versions-account")
		channel.Models = old + "," + current
		channel.ModelMapping = common.GetPointer(fmt.Sprintf(`{"%s":"deployment-old","%s":"deployment-current"}`, old, current))
		h.install(t, channel)
		require.NoError(t, model.DB.Create(&model.Token{UserId: h.userID, Key: scopedKey, Status: common.TokenStatusEnabled,
			ExpiredTime: -1, UnlimitedQuota: true, Group: "default", ModelLimitsEnabled: true, ModelLimits: current}).Error)
		getModels := func(key string) []string {
			r := send(http.MethodGet, "/api/v3/models", "", key)
			require.Equal(t, 200, r.Code, r.Body.String())
			var page struct{ Data []ack }
			require.NoError(t, common.Unmarshal(r.Body.Bytes(), &page))
			var ids []string
			for _, item := range page.Data {
				ids = append(ids, item.ID)
			}
			return ids
		}
		assert.ElementsMatch(t, []string{old, current}, getModels(relayTestToken))
		assert.Equal(t, []string{current}, getModels(scopedKey))
		h.upstream.reset()
		h.upstream.respond = func(w http.ResponseWriter, _ int, req capturedRequest) {
			w.Header().Set("Content-Type", "application/json")
			if req.Method == http.MethodGet {
				_, _ = fmt.Fprintf(w, `{"id":%q,"model":%q,"status":"succeeded","draft":true,"resolution":"480p","duration":4,"usage":{"total_tokens":1000,"completion_tokens":1000},"content":{"video_url":"https://ark-acg-cn-beijing.tos-cn-beijing.volces.com/draft.mp4"}}`, draftID, old)
				return
			}
			var body struct{ Model string }
			if !assert.NoError(t, common.UnmarshalJsonStr(req.Body, &body)) {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			id, ok := map[string]string{"deployment-old": draftID, "deployment-current": videoID, "deployment-replacement": remappedID}[body.Model]
			if !assert.True(t, ok, "unexpected model sent upstream: %s", body.Model) {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = fmt.Fprintf(w, `{"id":%q}`, id)
		}
		text := func(id string, draft bool) string {
			return fmt.Sprintf(`{"model":%q,"content":[{"type":"text","text":"Bird"}],"draft":%t,"duration":4,"resolution":"480p"}`, id, draft)
		}
		r := send(http.MethodPost, arkvideo.Path, text(old, true), scopedKey)
		require.Equal(t, http.StatusForbidden, r.Code, r.Body.String())
		require.Equal(t, draftID, call(http.MethodPost, arkvideo.Path, text(old, true)).ID)
		r = send(http.MethodPost, arkvideo.Path, text(current, false), scopedKey)
		require.Equal(t, http.StatusOK, r.Code, r.Body.String())
		assert.JSONEq(t, fmt.Sprintf(`{"id":%q}`, videoID), r.Body.String())
		var draft model.Task
		require.NoError(t, model.DB.Where("channel_id = ? AND action = ?", channel.Id, "draft").First(&draft).Error)
		require.NoError(t, service.UpdateVideoTasks(t.Context(), draft.Platform, map[int][]string{channel.Id: {draftID}}, map[string]*model.Task{draftID: &draft}))
		require.NoError(t, model.DB.First(&draft, draft.ID).Error)
		require.Equal(t, model.TaskStatus(model.TaskStatusSuccess), draft.Status)

		channel.Models = current
		channel.ModelMapping = common.GetPointer(fmt.Sprintf(`{"%s":"deployment-replacement"}`, current))
		require.NoError(t, channel.Update())
		model.InitChannelCache()
		assert.Equal(t, []string{current}, getModels(relayTestToken))
		r = send(http.MethodPost, arkvideo.Path, text(current, false), scopedKey)
		require.Equal(t, http.StatusOK, r.Code, r.Body.String())
		assert.JSONEq(t, fmt.Sprintf(`{"id":%q}`, remappedID), r.Body.String())
		h.upstream.reset()
		r = send(http.MethodPost, arkvideo.Path, text(old, false), relayTestToken)
		require.GreaterOrEqual(t, r.Code, 400, r.Body.String())

		// The old model is now available only on another account. Neither the
		// admin token pin nor the owned draft may revive it on its former route.
		alternative := h.pluginChannel("seedance-metered", "other-account")
		alternative.Models = old
		alternative.ModelMapping = common.GetPointer(fmt.Sprintf(`{"%s":"deployment-old"}`, old))
		require.NoError(t, alternative.Insert())
		model.InitChannelCache()
		require.NoError(t, model.DB.Model(&model.User{}).Where("id = ?", h.userID).Update("role", common.RoleAdminUser).Error)
		adminPin := fmt.Sprintf("%s-%d", relayTestToken, channel.Id)
		assert.Equal(t, []string{current}, getModels(adminPin))
		r = send(http.MethodPost, arkvideo.Path, text(old, false), adminPin)
		require.Equal(t, http.StatusNotFound, r.Code, r.Body.String())
		final := fmt.Sprintf(`{"model":%q,"resolution":"1080p","content":[{"type":"draft_task","draft_task":{"id":%q}}]}`, old, draftID)
		r = send(http.MethodPost, arkvideo.Path, final, relayTestToken)
		require.Equal(t, http.StatusNotFound, r.Code, r.Body.String())
		assert.Empty(t, h.upstream.captured())
	})
}
