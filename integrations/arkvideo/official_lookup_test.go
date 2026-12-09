package arkvideo

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The upstream acknowledges a paid creation with its private ID. Its first
// detail result lacks an official ID; the next one includes it before the
// ordinary worker has stored a new receipt or settled the task.
func TestArkCreateWaitsForConfirmedIDAndCanImmediatelyQuery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const name = "doubao-seedance-2-5-260628"
		const official = "cgt-20261209091100-test3"
		const private = "private-order"
		const account = "fixture-key"
		db := arkTestDB(t, sqlite.Open(":memory:"))
		previousDB, previousCache := model.DB, common.MemoryCacheEnabled
		model.DB, common.MemoryCacheEnabled = db, false
		t.Cleanup(func() { model.DB, common.MemoryCacheEnabled = previousDB, previousCache })
		require.NoError(t, db.AutoMigrate(&model.Channel{}))
		base, setting := "https://corp.tokenstack.cc", `{"task_plugin_key":"seedance-metered"}`
		channel := &model.Channel{Type: constant.ChannelTypeTaskPlugin, Status: common.ChannelStatusEnabled,
			BaseURL: &base, Setting: &setting, Key: account}
		require.NoError(t, db.Create(channel).Error)
		client, err := service.GetHttpClientWithProxySettings("", channel.GetSetting())
		require.NoError(t, err)
		originalTransport := client.Transport
		t.Cleanup(func() { client.Transport = originalTransport })
		var readTimes []time.Time
		client.Transport = callbackReceiver(func(r *http.Request) (*http.Response, error) {
			assert.Equal(t, "GET", r.Method)
			assert.Equal(t, base+"/api/v1/private/sd2/generations/tasks/"+private, r.URL.String())
			assert.Equal(t, "Bearer "+account, r.Header.Get("Authorization"))
			readTimes = append(readTimes, time.Now())
			body := `{"id":"private-order","status":"queued"}`
			if len(readTimes) > 1 {
				body = `{"id":"private-order","volc_task_id":"` + official + `","status":"succeeded","private_billing":"redacted from customers"}`
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header), Request: r}, nil
		})

		submits, owner := 0, 48
		engine := gin.New()
		engine.Use(func(c *gin.Context) { c.Set("id", owner); defer common.CleanupBodyStorage(c); c.Next() })
		engine.POST(Path, Envelope(), Submit(), func(c *gin.Context) {
			submits++
			task := model.Task{TaskID: common.GetContextKeyString(c, constant.ContextKeyReservedTaskID), UserId: owner,
				ChannelId: channel.Id, Platform: pluginKey, Status: model.TaskStatusSubmitted, Quota: 19,
				PrivateData: model.TaskPrivateData{UpstreamTaskID: private}, Properties: model.Properties{OriginModelName: name}}
			require.NotEmpty(t, task.TaskID)
			task.SetData(map[string]string{"id": private, "status": "queued"})
			require.NoError(t, db.Create(&task).Error)
			c.JSON(http.StatusOK, gin.H{"id": task.TaskID})
		})
		engine.GET(Path+"/:task_id", Envelope(), Query)
		request := func(method, path string) *httptest.ResponseRecorder {
			ctx, cancel := context.WithTimeout(t.Context(), 14*time.Second)
			defer cancel()
			var body io.Reader
			if method == "POST" {
				body = strings.NewReader(`{"model":"` + name + `","content":[{"type":"text","text":"a tree"}]}`)
			}
			req := httptest.NewRequestWithContext(ctx, method, path, body)
			if method == "POST" {
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Idempotency-Key", "delayed-official-id")
			}
			w := httptest.NewRecorder()
			engine.ServeHTTP(w, req)
			return w
		}
		ack := request("POST", Path)
		require.Equal(t, http.StatusOK, ack.Code, ack.Body.String())
		require.JSONEq(t, `{"id":"`+official+`"}`, ack.Body.String())
		require.Len(t, readTimes, 2)
		assert.Equal(t, 5*time.Second, readTimes[1].Sub(readTimes[0]))
		query := request("GET", Path+"/"+official)
		require.Equal(t, http.StatusOK, query.Code, query.Body.String())
		var item map[string]any
		require.NoError(t, common.Unmarshal(query.Body.Bytes(), &item))
		assert.Equal(t, official, item["id"])
		assert.Equal(t, name, item["model"])
		assert.Equal(t, "queued", item["status"])
		assert.NotContains(t, query.Body.String(), private)
		assert.NotContains(t, query.Body.String(), "private_billing")
		replay := request("POST", Path)
		require.Equal(t, http.StatusOK, replay.Code, replay.Body.String())
		assert.JSONEq(t, ack.Body.String(), replay.Body.String())
		assert.Equal(t, 1, submits)
		assert.Len(t, readTimes, 2)
		var task model.Task
		require.NoError(t, db.Where("user_id = ?", owner).Take(&task).Error)
		assert.EqualValues(t, 19, task.Quota)
		assert.Equal(t, model.TaskStatus(model.TaskStatusSubmitted), task.Status, "the lookup must leave settlement to the regular poller")
		assert.Empty(t, OfficialTaskID(&task), "the lookup binds the order without overwriting the worker's receipt")
		owner++
		assert.Equal(t, http.StatusNotFound, request("GET", Path+"/"+official).Code)
		assert.Len(t, readTimes, 2)
	})
}

func TestOfficialIDLookupMatchesTheRequestedPrivateTask(t *testing.T) {
	const private = "task_submit201"
	const id = "cgt-20261209103000-a1"
	for _, tc := range []struct {
		name string
		code int
		body string
		want string
	}{
		{"private and official", 200, `{"id":"task_submit201","volc_task_id":"` + id + `"}`, id},
		{"official and private", 200, `{"id":"` + id + `","platform_task_id":"task_submit201"}`, id},
		{"explicit submit alias", 200, `{"id":"` + id + `","platform_task_id":"0123456789ABCDEFGHJKMNPQRS","task_id":"task_submit201"}`, id},
		{"foreign submit alias and platform", 200, `{"id":"` + id + `","platform_task_id":"0123456789ABCDEFGHJKMNPQRS","task_id":"task_foreign"}`, ""},
		{"foreign submit alias only", 200, `{"id":"` + id + `","task_id":"task_foreign"}`, ""},
		{"matching failed job", 200, `{"id":"` + id + `","platform_task_id":"task_submit201","status":"failed","error":{"message":"job failed"}}`, id},
		{"failed job with no association", 200, `{"id":"` + id + `","status":"failed","error":{"message":"job failed"}}`, ""},
		{"body reports failure", 200, `{"id":"` + id + `","success":false}`, ""},
		{"body contains an error", 200, `{"id":"` + id + `","error":{"message":"unavailable"}}`, ""},
		{"official only", 200, `{"id":"` + id + `"}`, id},
		{"private only", 200, `{"id":"task_submit201"}`, ""},
		{"malformed official", 200, `{"id":"task_submit201","volc_task_id":"cgt-invalid"}`, ""},
		{"foreign private ID", 200, `{"id":"provider-2","volc_task_id":"` + id + `"}`, ""},
		{"foreign platform task", 200, `{"id":"` + id + `","platform_task_id":"provider-2"}`, ""},
		{"different official IDs", 200, `{"id":"` + id + `","volc_task_id":"cgt-20261209103000-b2"}`, ""},
		{"redirect", 307, `{"id":"` + id + `"}`, ""},
		{"unavailable", 503, `{"id":"` + id + `"}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			readCount := 0
			client := &http.Client{Transport: callbackReceiver(func(r *http.Request) (*http.Response, error) {
				readCount++
				require.Equal(t, 1, readCount, "a redirect must not receive the channel credential")
				assert.Equal(t, http.MethodGet, r.Method)
				assert.Equal(t, "https://corp.tokenstack.cc/api/v1/private/sd2/generations/tasks/task_submit201", r.URL.String())
				assert.Equal(t, "Bearer test-key", r.Header.Get("Authorization"))
				headers := http.Header{}
				if tc.code == 307 {
					headers.Set("Location", "https://unrelated.example/next")
				}
				return &http.Response{StatusCode: tc.code, Header: headers, Body: io.NopCloser(strings.NewReader(tc.body)), Request: r}, nil
			})}
			assert.Equal(t, tc.want, readOfficialID(t.Context(), client, "test-key", private))
			assert.Equal(t, 1, readCount)
		})
	}
}

func TestOfficialIDLookupEndsWithTheCallerOrItsOwnTimeout(t *testing.T) {
	for _, cancelCaller := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			start := time.Now()
			client := &http.Client{Transport: callbackReceiver(func(r *http.Request) (*http.Response, error) {
				if cancelCaller {
					cancel()
				}
				<-r.Context().Done()
				return nil, r.Context().Err()
			})}
			assert.Empty(t, readOfficialID(ctx, client, "test-key", "private-order"))
			if cancelCaller {
				assert.Zero(t, time.Since(start))
			} else {
				assert.Positive(t, time.Since(start))
				assert.Less(t, time.Since(start), 5*time.Second, "an unavailable detail endpoint must not occupy the next poll interval")
			}
		})
	}
}
