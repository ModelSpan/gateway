package arkvideo

import (
	"context"
	"io"
	"time"

	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func reserve(db *gorm.DB, owner int, key, payloadHash, callback string) (order, bool, error) {
	return reserveOrder(db, order{OwnerID: owner, PayloadHash: payloadHash, CallbackURL: callback}, key)
}

func arkTestDB(t *testing.T, driver gorm.Dialector) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(driver, &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	if driver.Name() == "sqlite" {
		sqlDB.SetMaxOpenConns(1)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	require.NoError(t, db.AutoMigrate(&order{}, &model.Task{}))
	return db
}

func TestArkReservationDatabases(t *testing.T) {
	dialects := map[string]gorm.Dialector{"sqlite": sqlite.Open("file:" + uuid.NewString() + "?mode=memory&cache=shared")}
	if dsn := os.Getenv("MODELSPAN_TEST_MYSQL_DSN"); dsn != "" {
		dialects["mysql"] = mysql.Open(dsn)
	}
	if dsn := os.Getenv("MODELSPAN_TEST_POSTGRES_DSN"); dsn != "" {
		dialects["postgres"] = postgres.Open(dsn)
	}
	for name, dialect := range dialects {
		t.Run(name, func(t *testing.T) {
			db := arkTestDB(t, dialect)
			key := uuid.NewString()
			var wg sync.WaitGroup
			var rows [4]order
			var acquired [4]bool
			var errors [4]error
			for i := range rows {
				wg.Go(func() { rows[i], acquired[i], errors[i] = reserve(db, 81, key, "payload", "") })
			}
			wg.Wait()
			claimed := 0
			for i := range rows {
				require.NoError(t, errors[i])
				assert.Equal(t, rows[0].TaskID, rows[i].TaskID)
				if acquired[i] {
					claimed++
				}
			}
			assert.Equal(t, 1, claimed)
			_, _, err := reserve(db, 81, key, "different", "")
			assert.ErrorIs(t, err, errKeyConflict)
			other, fresh, err := reserve(db, 82, key, "payload", "")
			require.NoError(t, err)
			assert.True(t, fresh)
			assert.NotEqual(t, other.TaskID, rows[0].TaskID)
			body := uuid.NewString()
			pending, fresh, err := reserve(db, 81, "", body, "")
			require.NoError(t, err)
			require.True(t, fresh)
			duplicate, fresh, err := reserve(db, 81, "", body, "")
			require.NoError(t, err)
			assert.False(t, fresh)
			assert.Equal(t, pending.TaskID, duplicate.TaskID)
			again, fresh, err := reserve(db, 81, pending.AutoKey, body, "")
			require.NoError(t, err)
			assert.False(t, fresh)
			assert.Equal(t, pending.TaskID, again.TaskID)

			// Concurrent lookups and the regular worker can see the same
			// receipt. Only that owner/order may bind the confirmed ID.
			official := "cgt-20261209113000-" + key[:8]
			assert.Error(t, bindOfficialID(db, &pending, "provider-private"))
			var bindErrors [2]error
			for i := range bindErrors {
				wg.Go(func() {
					copyOfOrder := pending
					bindErrors[i] = bindOfficialID(db, &copyOfOrder, official)
				})
			}
			wg.Wait()
			for _, err := range bindErrors {
				require.NoError(t, err)
			}
			assert.Error(t, bindOfficialID(db, &pending, official+"other"))
			assert.Error(t, bindOfficialID(db, &other, official))
			local, err := LocalTaskID(db, pending.OwnerID, official)
			require.NoError(t, err)
			assert.Equal(t, pending.TaskID, local)
			_, err = LocalTaskID(db, other.OwnerID, official)
			assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
		})
	}
}

func TestArkCreateQueryAndReplay(t *testing.T) {
	db := arkTestDB(t, sqlite.Open("file:"+uuid.NewString()+"?mode=memory&cache=shared"))
	original := model.DB
	model.DB = db
	t.Cleanup(func() { model.DB = original })
	const id = "cgt-20261207080000-qa01"
	user := 71
	submits := 0
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(func(c *gin.Context) { c.Set("id", user); defer common.CleanupBodyStorage(c); c.Next() })
	engine.POST(Path, Envelope(), Submit(), func(c *gin.Context) {
		submits++
		assert.Equal(t, "/v1/videos", c.Request.URL.Path)
		var normalized map[string]any
		require.NoError(t, common.UnmarshalBodyReusable(c, &normalized))
		assert.Equal(t, "doubao-seedance-2-5-260628", normalized["model"])
		local := common.GetContextKeyString(c, constant.ContextKeyReservedTaskID)
		require.NotEmpty(t, local)
		task := model.Task{TaskID: local, UserId: user, Platform: pluginKey, Status: model.TaskStatusSuccess, Properties: model.Properties{OriginModelName: normalized["model"].(string)}}
		task.SetData(map[string]any{"id": "private", "volc_task_id": id, "model": "another model", "billing": map[string]any{"private_charge": 32}, "error": map[string]any{"message": "private detail"}, "resolution": "480p", "duration": 4, "updated_at": 123, "seed": 0, "generate_audio": false, "usage": map[string]any{"completion_tokens": 45000, "total_tokens": 45000, "wholesale_currency": "CNY"}, "content": map[string]any{"video_url": "https://ark-acg-cn-beijing.tos-cn-beijing.volces.com/videos/a.mp4?signed=1", "billing_report": "internal"}})
		require.NoError(t, db.Create(&task).Error)
		c.Header("X-Private", "sensitive")
		c.JSON(200, gin.H{"id": local, "origin": "sensitive"})
	})
	engine.GET(Path+"/:task_id", Envelope(), Query)
	hit := func(method, path, body, key string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		engine.ServeHTTP(rec, req)
		return rec
	}
	const payload = `{"content":[{"type":"text","text":"hello"}],"model":"doubao-seedance-2-5-260628","resolution":"480p","duration":4,"callback_url":"https://example.org/notification"}`
	first := hit("POST", Path, payload, "stable")
	require.Equal(t, 200, first.Code, first.Body.String())
	assert.JSONEq(t, `{"id":"`+id+`"}`, first.Body.String())
	assert.Empty(t, first.Header().Get("X-Private"))
	require.Equal(t, 200, hit("POST", Path, payload, "stable").Code)
	assert.Equal(t, 1, submits)
	assert.Equal(t, 409, hit("POST", Path, strings.Replace(payload, "hello", "new", 1), "stable").Code)
	assert.Equal(t, 1, submits)
	rec := hit("GET", Path+"/"+id, "", "")
	require.Equal(t, 200, rec.Code, rec.Body.String())
	assert.JSONEq(t, `{"id":"`+id+`","model":"doubao-seedance-2-5-260628","created_at":0,"updated_at":123,"status":"succeeded","duration":4,"resolution":"480p","seed":0,"generate_audio":false,"usage":{"completion_tokens":45000,"total_tokens":45000},"content":{"video_url":"https://ark-acg-cn-beijing.tos-cn-beijing.volces.com/videos/a.mp4?signed=1"}}`, rec.Body.String())
	requireCallbackPayload(t, db, rec.Body.String())
	user = 72
	rec = hit("GET", Path+"/"+id, "", "")
	assert.Equal(t, 404, rec.Code)
	assert.NotContains(t, rec.Body.String(), "private")
	draft := `{"model":"seedance-2-5","content":[{"type":"draft_task","draft_task":{"id":"` + id + `"}}]}`
	assert.Equal(t, 404, hit("POST", Path, draft, "foreign").Code)
	assert.Equal(t, 1, submits)
}

func TestArkDoesNotExposeUnsupportedReceiptURLs(t *testing.T) {
	task := model.Task{Status: model.TaskStatusSuccess}
	for _, address := range []string{"https://private.example/video", "https://ark-acg-cn-beijing.tos-cn-beijing.volces.com.example/video", "https://user@ark-acg-cn-beijing.tos-cn-beijing.volces.com/video", "https://ark-acg-cn-beijing.tos-cn-beijing.volces.com:123/video"} {
		task.SetData(map[string]any{"duration": 4, "resolution": "480p", "usage": map[string]int{"total_tokens": 1, "completion_tokens": 1}, "content": map[string]string{"video_url": address}})
		result, err := officialSnapshot(&task, "cgt-20261207080000-test")
		assert.Error(t, err)
		assert.Nil(t, result)
	}
}

func TestVariantReceiptMatchesRequestedModel(t *testing.T) {
	const id = "cgt-20261207080000-test"
	const fast = "doubao-seedance-2-0-fast-260128"
	const mini = "doubao-seedance-2-0-mini-260615"
	const flash = "doubao-seedance-2-5-flash-261115"
	for _, tc := range []struct {
		public, mapped, receipt string
		want                    string
	}{
		{fast, "ep-fast", fast, fast},
		{mini, "seedance-2-0-mini", mini, mini},
		{"seedance-2-5-flash", flash, flash, flash},
		{fast, "ep-fast", mini, ""},
		{flash, "seedance-2-5", "doubao-seedance-2-5-260628", ""},
		{fast, "seedance-2-0-fast", "doubao-seedance-2-0-fast-270101", ""},
		{mini, "", "doubao-seedance-2-0-flash-260615", ""},
	} {
		task := model.Task{Status: model.TaskStatusInProgress, Properties: model.Properties{OriginModelName: tc.public, UpstreamModelName: tc.mapped}}
		task.SetData(map[string]string{"model": tc.receipt, "status": "running"})
		result, err := officialSnapshot(&task, id)
		if tc.want == "" {
			assert.Error(t, err, "%+v", tc)
			continue
		}
		require.NoError(t, err)
		assert.Equal(t, tc.want, result["model"])
	}
}

func TestInterruptedArkWaitKeepsReservation(t *testing.T) {
	db := arkTestDB(t, sqlite.Open("file:"+uuid.NewString()+"?mode=memory&cache=shared"))
	original := model.DB
	model.DB = db
	t.Cleanup(func() { model.DB = original })
	o, _, err := reserve(db, 91, "metered", "payload", "")
	require.NoError(t, err)
	e := gin.New()
	e.GET("/", Envelope(), func(c *gin.Context) { awaitOfficial(c, &o) })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	assert.Equal(t, 503, rec.Code)
	assert.NotEmpty(t, rec.Header().Get("Retry-After"))
	assert.NotContains(t, rec.Body.String(), o.TaskID)
	replay, newOrder, err := reserve(db, 91, "metered", "payload", "")
	require.NoError(t, err)
	assert.False(t, newOrder)
	assert.Equal(t, o.TaskID, replay.TaskID)
}

func TestArkSDKReplayWithoutExtraHeaders(t *testing.T) {
	db := arkTestDB(t, sqlite.Open("file:"+uuid.NewString()+"?mode=memory&cache=shared"))
	previous := model.DB
	model.DB = db
	t.Cleanup(func() { model.DB = previous })

	const name = "doubao-seedance-2-5-260628"
	const id = "cgt-20261207080000-qd01"
	const payload = `{"model":"` + name + `","content":[{"type":"text","text":"Rain"}]}`
	limits := map[string]bool{name: true}
	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		defer common.CleanupBodyStorage(c)
		c.Set("id", 35)
		common.SetContextKey(c, constant.ContextKeyTokenModelLimitEnabled, true)
		common.SetContextKey(c, constant.ContextKeyTokenModelLimit, limits)
		c.Next()
	})
	firstCtx, disconnect := context.WithCancel(context.Background())
	t.Cleanup(disconnect)
	submits := 0
	var task model.Task
	engine.POST(Path, Envelope(), Submit(), func(c *gin.Context) {
		submits++
		projected, _ := common.GetContextKeyType[map[string]bool](c, constant.ContextKeyTokenModelLimit)
		assert.True(t, projected[name])
		assert.False(t, projected["seedance-2-5"])
		assert.False(t, projected["seedance-2-0"])
		var body map[string]any
		require.NoError(t, common.UnmarshalBodyReusable(c, &body))
		assert.Len(t, body, 2)
		local := common.GetContextKeyString(c, constant.ContextKeyReservedTaskID)
		task = model.Task{TaskID: local, UserId: 35, Platform: pluginKey, Status: model.TaskStatusSubmitted,
			Properties: model.Properties{OriginModelName: name}}
		if submits == 1 {
			require.NoError(t, db.Create(&task).Error)
			disconnect() // The connection closed before Ark assigned its ID.
		} else {
			task.SetData(map[string]string{"volc_task_id": "cgt-20261207080000-qd02"})
			require.NoError(t, db.Create(&task).Error)
		}
		c.JSON(200, gin.H{"id": local})
	})
	engine.GET(Path+"/:task_id", Envelope(), Query)
	call := func(ctx context.Context, method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, r)
		return w
	}
	const sdkOptions = `,"safety_identifier":null,"callback_url":null,"return_last_frame":null,"service_tier":null,"execution_expires_after":null,"priority":null,"generate_audio":null,"draft":null,"camera_fixed":null,"watermark":null,"seed":null,"resolution":null,"ratio":null,"duration":null,"frames":null,"tools":null,"output_format":null,"omni_reference_task_type":null}`
	first := call(firstCtx, "POST", Path, strings.TrimSuffix(payload, "}")+sdkOptions)
	assert.Equal(t, 503, first.Code)
	assert.Empty(t, first.Header().Get("Idempotency-Key"))
	assert.NotContains(t, first.Body.String(), "Idempotency")
	assert.NotContains(t, first.Body.String(), "TaskIdPending")
	require.Equal(t, 1, submits)
	task.SetData(map[string]string{"volc_task_id": id})
	require.NoError(t, db.Save(&task).Error)

	second := call(context.Background(), "POST", Path, payload)
	require.Equal(t, 200, second.Code, second.Body.String())
	assert.JSONEq(t, `{"id":"`+id+`"}`, second.Body.String())
	assert.Empty(t, second.Header().Get("Idempotency-Key"))
	require.Equal(t, 1, submits)
	assert.Equal(t, 200, call(context.Background(), "GET", Path+"/"+id, "").Code)
	assert.Equal(t, 403, call(context.Background(), "POST", Path, strings.Replace(payload, name, "doubao-seedance-2-0-260128", 1)).Code)
	assert.Equal(t, map[string]bool{name: true}, limits)

	// A deliberately repeated job after a successful create is a new order.
	third := call(context.Background(), "POST", Path, payload)
	assert.Equal(t, 200, third.Code, third.Body.String())
	assert.JSONEq(t, `{"id":"cgt-20261207080000-qd02"}`, third.Body.String())
	assert.Equal(t, 2, submits)
}

func TestOpenAICallbackKeepsPublicTaskFormat(t *testing.T) {
	db := arkTestDB(t, sqlite.Open("file:"+uuid.NewString()+"?mode=memory&cache=shared"))
	previousDB, previousRegistry := model.DB, jsplugin.DefaultRegistry
	model.DB = db
	jsplugin.DefaultRegistry = jsplugin.NewRegistry()
	t.Cleanup(func() { model.DB = previousDB; jsplugin.DefaultRegistry = previousRegistry })
	source, err := os.ReadFile("../tokenstack/plugin.js")
	require.NoError(t, err)
	_, err = jsplugin.DefaultRegistry.Register(string(source), jsplugin.Options{})
	require.NoError(t, err)
	engine := gin.New()
	engine.Use(func(c *gin.Context) { c.Set("id", 31); defer common.CleanupBodyStorage(c); c.Next() })
	requests := 0
	engine.POST("/v1/videos", OpenAICallback(), func(c *gin.Context) {
		requests++
		id := common.GetContextKeyString(c, constant.ContextKeyReservedTaskID)
		if id == "" {
			c.JSON(200, gin.H{"ordinary": true})
			return
		}
		var body map[string]any
		require.NoError(t, common.UnmarshalBodyReusable(c, &body))
		assert.NotContains(t, body, "callback_url")
		assert.Equal(t, "Ocean", body["prompt"])
		task := model.Task{TaskID: id, UserId: 31, Platform: pluginKey, Status: model.TaskStatusSubmitted, Properties: model.Properties{OriginModelName: "seedance-2-5"}}
		require.NoError(t, db.Create(&task).Error)
		c.JSON(200, task.ToOpenAIVideo())
	})
	call := func(payload string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/videos", strings.NewReader(payload))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Idempotency-Key", "openai-key")
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, r)
		return w
	}
	const payload = `{"model":"seedance-2-5","prompt":"Ocean","seconds":4,"callback_url":"https://example.org/notification"}`
	first := call(payload)
	require.Equal(t, 200, first.Code, first.Body.String())
	var response map[string]any
	require.NoError(t, common.Unmarshal(first.Body.Bytes(), &response))
	assert.Equal(t, "queued", response["status"])
	assert.Equal(t, "video", response["object"])
	assert.NotContains(t, response, "volc_task_id")
	var o order
	require.NoError(t, db.Where("task_id = ?", response["id"]).Take(&o).Error)
	assert.Equal(t, "openai_video", o.CallbackFormat)
	assert.Nil(t, o.OfficialID)
	replay := call(payload)
	assert.JSONEq(t, first.Body.String(), replay.Body.String())
	assert.Equal(t, 1, requests)
	task, err := syncOrder(db, &o)
	require.NoError(t, err)
	snapshot, err := openAISnapshot(task)
	require.NoError(t, err)
	assert.Equal(t, response, snapshot)
	encoded, err := common.Marshal(snapshot)
	require.NoError(t, err)
	requireCallbackPayload(t, db, string(encoded))
	assert.JSONEq(t, `{"ordinary":true}`, call(`{"model":"seedance-2-5","prompt":"Ocean"}`).Body.String())
	assert.JSONEq(t, `{"ordinary":true}`, call(`{"model":"elsewhere","callback_url":"https://example.org/notification"}`).Body.String())
	assert.Equal(t, 3, requests)
}

func TestArkBindsOnlyConfirmedProviderID(t *testing.T) {
	db := arkTestDB(t, sqlite.Open("file:"+uuid.NewString()+"?mode=memory&cache=shared"))
	o, fresh, err := reserve(db, 37, "job", "body", "")
	require.NoError(t, err)
	require.True(t, fresh)
	task := model.Task{TaskID: o.TaskID, UserId: o.OwnerID, Platform: pluginKey, Status: model.TaskStatusSubmitted, PrivateData: model.TaskPrivateData{UpstreamTaskID: "private-platform-id"}}
	task.SetData(map[string]any{"id": "private-platform-id", "status": "queued"})
	require.NoError(t, db.Create(&task).Error)
	_, err = syncOrder(db, &o)
	require.NoError(t, err)
	assert.Nil(t, o.OfficialID)
	const cgt = "cgt-20261207151200-qabind"
	task.SetData(map[string]any{"volc_task_id": cgt, "platform_task_id": "private-platform-id", "status": "running"})
	require.NoError(t, db.Save(&task).Error)
	_, err = syncOrder(db, &o)
	require.NoError(t, err)
	require.NotNil(t, o.OfficialID)
	assert.Equal(t, cgt, *o.OfficialID)
	local, err := LocalTaskID(db, o.OwnerID, cgt)
	require.NoError(t, err)
	assert.Equal(t, o.TaskID, local)
	_, err = LocalTaskID(db, o.OwnerID+1, cgt)
	assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
	task.SetData(map[string]any{"volc_task_id": "cgt-20261207151400-another"})
	require.NoError(t, db.Save(&task).Error)
	_, err = syncOrder(db, &o)
	assert.Error(t, err)
}

func requireCallbackPayload(t *testing.T, db *gorm.DB, want string) {
	t.Helper()
	var delivered []string
	client := &http.Client{Transport: callbackReceiver(func(r *http.Request) (*http.Response, error) {
		assert.Equal(t, "https://example.org/notification", r.URL.String())
		assert.Empty(t, r.Header.Get("Authorization"))
		payload, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		delivered = append(delivered, string(payload))
		return &http.Response{StatusCode: 204, Body: http.NoBody, Header: make(http.Header)}, nil
	})}
	require.NoError(t, sendDueCallbacks(db, time.Now(), client))
	require.Len(t, delivered, 1)
	assert.JSONEq(t, want, delivered[0])
}
