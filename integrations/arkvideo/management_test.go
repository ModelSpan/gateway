package arkvideo

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestArkTaskManagementDatabases(t *testing.T) {
	dialects := []gorm.Dialector{sqlite.Open("file:" + uuid.NewString() + "?mode=memory&cache=shared")}
	if dsn := os.Getenv("MODELSPAN_TEST_MYSQL_DSN"); dsn != "" {
		dialects = append(dialects, mysql.Open(dsn))
	}
	if dsn := os.Getenv("MODELSPAN_TEST_POSTGRES_DSN"); dsn != "" {
		dialects = append(dialects, postgres.Open(dsn))
	}
	for _, dialect := range dialects {
		t.Run(dialect.Name(), func(t *testing.T) {
			db := arkTestDB(t, dialect)
			previous := model.DB
			model.DB = db
			t.Cleanup(func() { model.DB = previous })
			require.NoError(t, Migrate(db))
			owner := int(time.Now().UnixNano()%1000000000 + 1000)
			now := time.Now().UTC()
			seq := 0
			makeTask := func(user int, name string, state model.TaskStatus, receipt string, age time.Duration) (string, *model.Task) {
				seq++
				id := fmt.Sprintf("cgt-20261207120000-%x%d", owner, seq)
				o, _, err := reserve(db, user, uuid.NewString(), "payload", "")
				require.NoError(t, err)
				require.NoError(t, db.Model(&o).Updates(map[string]any{"official_id": id, "created_at": now.Add(-age)}).Error)
				task := model.Task{TaskID: o.TaskID, UserId: user, Platform: pluginKey, Status: state, Quota: 23,
					Properties: model.Properties{OriginModelName: name}}
				task.SetData(map[string]any{"volc_task_id": id, "status": receipt, "service_tier": "flex", "private_wholesale": "secret-data"})
				require.NoError(t, db.Create(&task).Error)
				return id, &task
			}
			queued, rq := makeTask(owner, "seedance-2-0", model.TaskStatusQueued, "queued", time.Minute)
			running, _ := makeTask(owner, "doubao-seedance-2-0-260128", model.TaskStatusInProgress, "running", 2*time.Minute)
			failed, rf := makeTask(owner, "seedance-2-5", model.TaskStatusFailure, "failed", 3*time.Minute)
			foreign, _ := makeTask(owner+1, "seedance-2-0", model.TaskStatusQueued, "queued", time.Minute)
			expired, _ := makeTask(owner, "seedance-2-0", model.TaskStatusFailure, "failed", 8*24*time.Hour)
			engine := gin.New()
			restricted := false
			engine.Use(func(c *gin.Context) {
				c.Set("id", owner)
				if restricted {
					common.SetContextKey(c, constant.ContextKeyTokenModelLimitEnabled, true)
					common.SetContextKey(c, constant.ContextKeyTokenModelLimit, map[string]bool{"seedance-2-0": true, "doubao-seedance-2-0-260128": true})
				}
				c.Next()
			})
			engine.GET(Path, Envelope(), List)
			engine.GET(Path+"/:task_id", Envelope(), Query)
			cancels, outcome := 0, 409
			engine.DELETE(Path+"/:task_id", Envelope(), func(c *gin.Context) {
				deleteTask(c, func(ctx context.Context, task *model.Task, id string) int {
					cancels++
					assert.Equal(t, rq.TaskID, task.TaskID)
					assert.Equal(t, queued, id)
					return outcome
				})
			})
			call := func(method, path string, want int) *httptest.ResponseRecorder {
				r := httptest.NewRequest(method, Path+path, nil)
				w := httptest.NewRecorder()
				engine.ServeHTTP(w, r)
				require.Equal(t, want, w.Code, w.Body.String())
				assert.NotContains(t, w.Body.String(), "secret-data")
				assert.NotContains(t, w.Body.String(), rq.TaskID)
				return w
			}
			list := func(q string, wantTotal int, ids ...string) {
				var result struct {
					Total int `json:"total"`
					Items []struct {
						ID string `json:"id"`
					} `json:"items"`
				}
				w := call(http.MethodGet, q, 200)
				require.NoError(t, common.Unmarshal(w.Body.Bytes(), &result))
				assert.Equal(t, wantTotal, result.Total)
				require.NotNil(t, result.Items)
				require.Len(t, result.Items, len(ids))
				for i, id := range ids {
					assert.Equal(t, id, result.Items[i].ID)
				}
			}
			require.NoError(t, db.Model(&order{}).Where("task_id = ?", rq.TaskID).Update("official_id", nil).Error)
			list("?filter.task_ids="+queued, 1, queued)
			call(http.MethodGet, "/"+queued, 200)
			list("?page_num=2&page_size=2", 3, failed)
			list("?filter.task_ids="+foreign+"&filter.task_ids="+queued+"&filter.task_ids="+failed, 2, queued, failed)
			list("?filter.status=running&filter.service_tier=flex&filter.model=doubao-seedance-2-0-260128", 1, running)
			list("?filter.status=queued&filter.service_tier=default", 0)
			for _, q := range []string{"?page_size=501", "?page_num=0", "?filter.status=pending", "?filter.service_tier=unknown"} {
				call("GET", q, 400)
			}
			restricted = true
			list("", 2, queued, running)
			call("DELETE", "/"+failed, 403)
			restricted = false
			call("DELETE", "/"+foreign, 404)
			call("GET", "/"+expired, 404)
			call("DELETE", "/"+running, 409)
			assert.Zero(t, cancels)
			call("DELETE", "/"+queued, 409)
			outcome = 503
			call("DELETE", "/"+queued, 503)
			list("?filter.status=queued", 1, queued)
			outcome = 200
			assert.JSONEq(t, "{}", call("DELETE", "/"+queued, 200).Body.String())
			call("DELETE", "/"+queued, 200)
			assert.Equal(t, 3, cancels)
			list("?filter.status=cancelled", 0)
			// Polling owns the terminal task status. Only an acknowledged
			// cancellation followed by the provider's failed receipt is cancelled.
			rq.SetData(map[string]any{"volc_task_id": queued, "status": "failed"})
			rq.Status = model.TaskStatusFailure
			require.NoError(t, db.Save(rq).Error)
			list("?filter.status=cancelled", 1, queued)
			cancelled := call("GET", "/"+queued, 200).Body.String()
			assert.Contains(t, cancelled, `"status":"cancelled"`)
			assert.NotContains(t, cancelled, `"error"`)
			require.NoError(t, db.Model(&order{}).Where("task_id = ?", rq.TaskID).Update("cancel_accepted_at", now.Add(-25*time.Hour)).Error)
			list("?filter.status=cancelled", 0)
			call("GET", "/"+queued, 404)
			assert.JSONEq(t, "{}", call("DELETE", "/"+failed, 200).Body.String())
			call("GET", "/"+failed, 404)
			call("DELETE", "/"+failed, 404)
			list("", 1, running)
			var preserved model.Task
			require.NoError(t, db.Where("task_id = ?", rf.TaskID).Take(&preserved).Error)
			assert.Equal(t, 23, preserved.Quota)
			local, err := LocalTaskID(db, owner, failed)
			require.NoError(t, err)
			assert.Equal(t, rf.TaskID, local)
		})
	}
}

func TestArkCancelResponseAcknowledgement(t *testing.T) {
	const id = "cgt-20261207123456-cancel"
	for _, test := range []struct {
		status int
		body   string
		want   int
	}{
		{200, "{}", 200}, {202, `{"success":true}`, 200}, {204, "", 200},
		{200, `{"error":{"message":"internal"}}`, 502}, {200, `{"success":false}`, 502},
		{200, "<html>gateway</html>", 502}, {400, "", 502}, {409, "", 409}, {429, "", 429},
		{307, "", 502},
	} {
		requests := 0
		client := &http.Client{Transport: callbackReceiver(func(r *http.Request) (*http.Response, error) {
			requests++
			assert.Equal(t, http.MethodDelete, r.Method)
			assert.Equal(t, "https://corp.tokenstack.cc/api/v1/private/sd2/generations/tasks/"+id, r.URL.String())
			assert.Equal(t, "Bearer channel-test", r.Header.Get("Authorization"))
			header := make(http.Header)
			if test.status == 307 {
				header.Set("Location", "https://other.example/redirect")
			}
			return &http.Response{StatusCode: test.status, Header: header, Body: io.NopCloser(strings.NewReader(test.body)), Request: r}, nil
		})}
		assert.Equal(t, test.want, sendCancellation(context.Background(), client, "channel-test", id))
		assert.Equal(t, 1, requests)
	}
}
