package arkvideo

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type callbackReceiver func(*http.Request) (*http.Response, error)

func (r callbackReceiver) RoundTrip(req *http.Request) (*http.Response, error) { return r(req) }

func TestCallbackUsesOfficialReceiptAndRetries(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	conn, err := db.DB()
	require.NoError(t, err)
	conn.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = conn.Close() })
	require.NoError(t, db.AutoMigrate(&order{}, &model.Task{}))
	id := "cgt-20261207102411-sample"
	job, created, err := reserve(db, 24, "callback-test", "request", "https://notify.example.org/receive")
	require.NoError(t, err)
	require.True(t, created)
	task := &model.Task{UserId: job.OwnerID, TaskID: job.TaskID, Platform: pluginKey, Status: model.TaskStatusSuccess,
		Properties: model.Properties{OriginModelName: "seedance-2-0"}}
	task.Data = []byte(`{"id":"cgt-20261207102411-sample","billing":{"cost":123},"platform_task_id":"private","status":"succeeded","resolution":"480p","duration":4,"usage":{"total_tokens":40594,"completion_tokens":40594},"content":{"video_url":"https://ark-acg-cn-beijing.tos-cn-beijing.volces.com/sample.mp4"}}`)
	require.NoError(t, db.Create(task).Error)
	want, err := officialSnapshot(task, id)
	require.NoError(t, err)
	encoded, err := common.Marshal(want)
	require.NoError(t, err)
	var bodies []string
	client := &http.Client{Transport: callbackReceiver(func(req *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(req.Body)
		require.NoError(t, err)
		bodies = append(bodies, string(body))
		assert.Equal(t, http.MethodPost, req.Method)
		assert.Empty(t, req.Header.Get("Authorization"))
		if len(bodies) == 1 {
			return nil, errors.New("receiver temporarily offline")
		}
		return &http.Response{StatusCode: 204, Body: io.NopCloser(strings.NewReader("")), Header: http.Header{}}, nil
	})}
	now := time.Now()
	require.NoError(t, deliverCallback(db, job, now, client))
	// A second claimant holding the old lease must skip this delivery.
	require.NoError(t, deliverCallback(db, job, now, client))
	require.Len(t, bodies, 1)
	var saved order
	require.NoError(t, db.Take(&saved, "task_id = ?", job.TaskID).Error)
	assert.Equal(t, 1, saved.CallbackAttempts)
	assert.Equal(t, "succeeded", saved.CallbackPending)
	require.NoError(t, deliverCallback(db, saved, now.Add(3*time.Second), client))
	require.Len(t, bodies, 2)
	assert.Equal(t, bodies[0], bodies[1])
	assert.JSONEq(t, string(encoded), bodies[1])
	require.NoError(t, db.Take(&saved, "task_id = ?", job.TaskID).Error)
	assert.EqualValues(t, -1, saved.CallbackNextAt)
	assert.Empty(t, saved.CallbackURL)
}

func TestPublicCallbackDestinations(t *testing.T) {
	for _, raw := range []string{"http://public.example.org/callback", "file:///tmp/callback", "https://127.0.0.1/cb", "http://169.254.169.254/", "http://[::1]/", "https://LOCALHOST./x", "https://name:password@example.org/cb"} {
		assert.Error(t, validateCallbackURL(raw), raw)
	}
	require.NoError(t, validateCallbackURL("https://notify.example.org/video?id=ab"))
	require.ErrorIs(t, callbackClient.CheckRedirect(nil, nil), http.ErrUseLastResponse)
}

func TestOfficialSnapshotIncludesOnlyPublicReceiptFields(t *testing.T) {
	task := &model.Task{Status: model.TaskStatusSuccess, Properties: model.Properties{OriginModelName: "seedance-2-5"},
		PrivateData: model.TaskPrivateData{PluginState: []byte(`{"safety_identifier":"client-a"}`)}}
	task.Data = []byte(`{"model":"doubao-seedance-2-5-260628","status":"succeeded","resolution":"4k","duration":5,"ratio":"7:5",
		"service_tier":"default","output_format":"mov","execution_expires_after":3600,"priority":0,"safety_identifier":"client-a",
		"tools":[{"type":"web_search","private":"not public"}],"usage":{"total_tokens":123,"completion_tokens":123,
		"tool_usage":{"web_search":0,"private":"not public"}},"content":{"video_url":"https://ark-acg-cn-beijing.tos-cn-beijing.volces.com/a.mov",
		"last_frame_url":"https://ark-acg-cn-beijing.tos-cn-beijing.volces.com/frame.jpg"},"billing":{"cost":12}}`)
	const id = "cgt-20261207102411-sample"
	out, err := officialSnapshot(task, id)
	require.NoError(t, err)
	data, err := common.Marshal(out)
	require.NoError(t, err)
	assert.JSONEq(t, `{"id":"cgt-20261207102411-sample","model":"doubao-seedance-2-5-260628","status":"succeeded","created_at":0,
		"updated_at":0,"resolution":"4k","duration":5,"ratio":"7:5","service_tier":"default","output_format":"mov",
		"execution_expires_after":3600,"priority":0,"safety_identifier":"client-a","tools":[{"type":"web_search"}],
		"usage":{"total_tokens":123,"completion_tokens":123,"tool_usage":{"web_search":0}},
		"content":{"video_url":"https://ark-acg-cn-beijing.tos-cn-beijing.volces.com/a.mov",
		"last_frame_url":"https://ark-acg-cn-beijing.tos-cn-beijing.volces.com/frame.jpg"}}`, string(data))
	task.PrivateData.PluginState = nil
	out, err = officialSnapshot(task, id)
	require.NoError(t, err)
	assert.NotContains(t, out, "safety_identifier")
	task.Properties.OriginModelName = "seedance-2-0"
	_, err = officialSnapshot(task, id)
	require.Error(t, err)
	task.Status = model.TaskStatusFailure
	task.Data = []byte(`{"error":{"code":"InputTextSensitiveContentDetected","message":"non-public service and reference"}}`)
	out, err = officialSnapshot(task, id)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"code": "InputTextSensitiveContentDetected", "message": "Video generation did not complete."}, out["error"])
}
