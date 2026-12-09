package arkvideo

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const taskRetention = 7 * 24 * time.Hour
const providerOrigin = "https://corp.tokenstack.cc"

var providerTaskID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,96}$`)

type receiptState struct {
	Status string `json:"status"`
	Tier   string `json:"service_tier"`
}

func orderState(task *model.Task, o *order) (status, tier string) {
	var receipt receiptState
	_ = common.Unmarshal(task.Data, &receipt)
	tier = receipt.Tier
	if tier == "" {
		tier = "default"
	}
	return taskStatus(task.Status, receipt.Status, o.CancelAcceptedAt != nil), tier
}

func taskStatus(state model.TaskStatus, receipt string, cancellationAccepted bool) string {
	switch state {
	case model.TaskStatusSuccess:
		return "succeeded"
	case model.TaskStatusInProgress:
		return "running"
	case model.TaskStatusFailure:
		if receipt == "cancelled" || (receipt == "failed" && cancellationAccepted) {
			return "cancelled"
		}
		if receipt == "expired" {
			return "expired"
		}
		return "failed"
	default:
		return "queued"
	}
}

func cancellationExpired(status string, task *model.Task, o *order, now time.Time) bool {
	if status != "cancelled" {
		return false
	}
	at := max(task.FinishTime, task.UpdatedAt)
	if o.CancelAcceptedAt != nil {
		at = o.CancelAcceptedAt.Unix()
	}
	return at > 0 && now.Unix()-at >= 86400
}

func orderSnapshot(task *model.Task, o *order) (map[string]any, error) {
	out, err := officialSnapshot(task, *o.OfficialID)
	if err != nil {
		return nil, err
	}
	if o.CancelAcceptedAt != nil {
		if state, _ := orderState(task, o); state == "cancelled" {
			out["status"] = state
			delete(out, "error")
		}
	}
	return out, nil
}

func customerTask(c *gin.Context) (*order, *model.Task, bool) {
	owner := c.GetInt("id")
	if owner <= 0 {
		reject(c, 401, "AuthenticationError", "A valid API key is required.")
		return nil, nil, false
	}
	db := model.DB.WithContext(c.Request.Context())
	now := time.Now()
	var o order
	id := c.Param("task_id")
	err := db.Where("owner_id = ? AND official_id = ? AND hidden_at IS NULL AND created_at > ?", owner, id, now.Add(-taskRetention)).Take(&o).Error
	if errors.Is(err, gorm.ErrRecordNotFound) || err == nil && (o.OfficialID == nil || *o.OfficialID != id) {
		reject(c, 404, "NotFound", "The requested task was not found.")
		return nil, nil, false
	}
	if err != nil {
		reject(c, 503, "ServiceUnavailable", "The task could not be retrieved.")
		return nil, nil, false
	}
	task, err := syncOrder(db, &o)
	if err != nil {
		reject(c, 503, "ServiceUnavailable", "The task could not be retrieved.")
		return nil, nil, false
	}
	if !tokenAllows(c, task.Properties.OriginModelName) && !tokenAllows(c, TaskModel(task)) {
		reject(c, 403, "AccessDenied", "This model is unavailable for this API key.")
		return nil, nil, false
	}
	status, _ := orderState(task, &o)
	if cancellationExpired(status, task, &o, now) {
		reject(c, 404, "NotFound", "The requested task was not found.")
		return nil, nil, false
	}
	return &o, task, true
}

type taskFilter struct {
	status, model, tier string
	ids                 []string
	page, size          int
}

func parseTaskFilter(raw string) (taskFilter, bool) {
	values, err := url.ParseQuery(raw)
	if err != nil {
		return taskFilter{}, false
	}
	f := taskFilter{status: values.Get("filter.status"), model: values.Get("filter.model"), tier: values.Get("filter.service_tier"), ids: values["filter.task_ids"], page: 1, size: 20}
	if f.status != "" && !slices.Contains([]string{"queued", "running", "succeeded", "failed", "expired", "cancelled"}, f.status) ||
		f.tier != "" && !slices.Contains([]string{"default", "flex"}, f.tier) {
		return taskFilter{}, false
	}
	for key, out := range map[string]*int{"page_num": &f.page, "page_size": &f.size} {
		if values.Has(key) {
			value, err := strconv.Atoi(values.Get(key))
			if err != nil || value < 1 || (key == "page_size" && value > 500) {
				return taskFilter{}, false
			}
			*out = value
		}
	}
	return f, true
}

type listedTask struct {
	model.Task       `gorm:"embedded"`
	OfficialID       string
	CancelAcceptedAt *time.Time
}

func List(c *gin.Context) {
	owner := c.GetInt("id")
	if owner <= 0 {
		reject(c, 401, "AuthenticationError", "A valid API key is required.")
		return
	}
	filter, ok := parseTaskFilter(c.Request.URL.RawQuery)
	if !ok {
		reject(c, 400, "InvalidParameter", "The task list filters or pagination are invalid.")
		return
	}
	now := time.Now()
	db := model.DB.WithContext(c.Request.Context())
	q := db.Table("modelspan_ark_video_orders AS o").
		Select("o.official_id, o.cancel_accepted_at, t.task_id, t.status, t.data, t.properties, t.private_data, t.updated_at, t.submit_time, t.finish_time").
		Joins("INNER JOIN tasks AS t ON t.task_id = o.task_id AND t.user_id = o.owner_id").
		Where("o.owner_id = ? AND t.platform = ? AND o.hidden_at IS NULL AND o.created_at > ?", owner, pluginKey, now.Add(-taskRetention))
	if len(filter.ids) != 0 {
		q = q.Where("(o.official_id IN ? OR o.official_id IS NULL)", filter.ids)
	}
	rows, err := q.Order("o.created_at DESC, o.task_id DESC").Rows()
	if err != nil {
		reject(c, 503, "ServiceUnavailable", "The task list could not be retrieved.")
		return
	}
	defer rows.Close()
	items := make([]map[string]any, 0)
	var unbound []order
	total := 0
	for rows.Next() {
		var entry listedTask
		if err := db.ScanRows(rows, &entry); err != nil {
			reject(c, 503, "ServiceUnavailable", "The task list could not be retrieved.")
			return
		}
		task := &entry.Task
		if !tokenAllows(c, task.Properties.OriginModelName) && !tokenAllows(c, TaskModel(task)) ||
			filter.model != "" && filter.model != TaskModel(task) && filter.model != task.Properties.OriginModelName {
			continue
		}
		id := OfficialTaskID(task)
		if entry.OfficialID != "" {
			if id != "" && id != entry.OfficialID {
				reject(c, 502, "InvalidTaskResult", "The official task result is inconsistent.")
				return
			}
			id = entry.OfficialID
		}
		if !officialTaskID.MatchString(id) || len(filter.ids) > 0 && !slices.Contains(filter.ids, id) {
			continue
		}
		o := order{TaskID: task.TaskID, OwnerID: owner, OfficialID: &id, CancelAcceptedAt: entry.CancelAcceptedAt}
		state, tier := orderState(task, &o)
		if filter.status != "" && state != filter.status || filter.tier != "" && tier != filter.tier || cancellationExpired(state, task, &o, now) {
			continue
		}
		page := total/filter.size + 1
		total++
		if page == filter.page {
			out, err := orderSnapshot(task, &o)
			if err != nil {
				reject(c, 502, "InvalidTaskResult", "The official task result is incomplete.")
				return
			}
			items = append(items, out)
			if entry.OfficialID == "" {
				unbound = append(unbound, o)
			}
		}
	}
	if rows.Err() != nil {
		reject(c, 503, "ServiceUnavailable", "The task list could not be retrieved.")
		return
	}
	// A disconnected create may have missed a newly issued official ID.
	// Bind only this returned page after releasing the read cursor. Retrying
	// the same creation must still recover its existing paid order.
	for _, row := range unbound {
		expected := *row.OfficialID
		row.OfficialID = nil
		if _, err := syncOrder(db, &row); err != nil || row.OfficialID == nil || *row.OfficialID != expected {
			reject(c, 503, "ServiceUnavailable", "The task list could not be retrieved.")
			return
		}
	}
	respond(c, 200, gin.H{"items": items, "total": total})
}

func taskProviderClient(task *model.Task) (*http.Client, string) {
	ch, err := model.CacheGetChannel(task.ChannelId)
	if err != nil || ch == nil || ch.GetSetting().TaskPluginKey != pluginKey || strings.TrimRight(ch.GetBaseURL(), "/") != providerOrigin {
		return nil, ""
	}
	key := task.PrivateData.Key
	if key == "" && !ch.ChannelInfo.IsMultiKey {
		key = ch.Key
	}
	if key == "" {
		return nil, ""
	}
	client, err := service.GetHttpClientWithProxySettings(ch.GetSetting().Proxy, ch.GetSetting())
	if err != nil || client == nil {
		return nil, ""
	}
	return client, key
}

func providerTaskRequest(ctx context.Context, client *http.Client, method, key, id string) (*http.Response, error) {
	safe := *client
	safe.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	safe.Timeout = 15 * time.Second
	req, err := http.NewRequestWithContext(ctx, method, providerOrigin+"/api/v1/private/sd2/generations/tasks/"+url.PathEscape(id), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	return safe.Do(req)
}

func lookupOfficialID(ctx context.Context, task *model.Task) string {
	id := task.PrivateData.UpstreamTaskID
	if id == "" || id == task.TaskID {
		return ""
	}
	client, key := taskProviderClient(task)
	if client == nil {
		return ""
	}
	return readOfficialID(ctx, client, key, id)
}

func readOfficialID(ctx context.Context, client *http.Client, key, upstreamID string) string {
	if !providerTaskID.MatchString(upstreamID) {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	res, err := providerTaskRequest(ctx, client, http.MethodGet, key, upstreamID)
	if err != nil {
		return ""
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return ""
	}
	const limit = 256 << 10
	raw, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	var receipt struct {
		ID       string `json:"id"`
		Volc     string `json:"volc_task_id"`
		Platform string `json:"platform_task_id"`
		TaskID   string `json:"task_id"`
		Status   string `json:"status"`
		Error    any    `json:"error"`
		Success  *bool  `json:"success"`
	}
	if err != nil || len(raw) > limit || common.Unmarshal(raw, &receipt) != nil ||
		receipt.Success != nil && !*receipt.Success {
		return ""
	}
	// The submit receipt can use either private handle. The detail response
	// may contain both, alongside the official ID.
	taskAliasMatches := strings.HasPrefix(upstreamID, "task_") && receipt.TaskID == upstreamID
	if receipt.Platform != "" && receipt.Platform != upstreamID && !taskAliasMatches {
		return ""
	}
	if strings.HasPrefix(upstreamID, "task_") && strings.HasPrefix(receipt.TaskID, "task_") &&
		!taskAliasMatches && receipt.Platform != upstreamID && receipt.ID != upstreamID {
		return ""
	}
	if receipt.ID != "" && !officialTaskID.MatchString(receipt.ID) &&
		receipt.ID != upstreamID && !(taskAliasMatches && receipt.ID == receipt.Platform) {
		return ""
	}
	if receipt.Error != nil {
		// A failed job still has an official ID. A request-level error alone
		// does not establish that the provider found this particular task.
		_, taskError := receipt.Error.(map[string]any)
		if receipt.Status != "failed" || !taskError ||
			!(receipt.Platform == upstreamID || receipt.ID == upstreamID || taskAliasMatches) {
			return ""
		}
	}
	id := receipt.Volc
	if id != "" && !officialTaskID.MatchString(id) {
		return ""
	}
	for _, other := range []string{receipt.ID, receipt.TaskID} {
		if officialTaskID.MatchString(other) {
			if id != "" && other != id {
				return ""
			}
			id = other
		}
	}
	return id
}

// Only send a queued cancellation to an endpoint that guarantees it will
// refuse to remove a completed job. Its final receipt is required for billing.
func cancelQueued(ctx context.Context, task *model.Task, id string) int {
	client, key := taskProviderClient(task)
	if client == nil {
		return http.StatusServiceUnavailable
	}
	return sendCancellation(ctx, client, key, id)
}

func sendCancellation(ctx context.Context, client *http.Client, key string, id string) int {
	res, err := providerTaskRequest(ctx, client, http.MethodDelete, key, id)
	if err != nil {
		return http.StatusServiceUnavailable
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case 200, 202, 204:
		raw, err := io.ReadAll(io.LimitReader(res.Body, 16385))
		var body struct {
			Error   any   `json:"error"`
			Success *bool `json:"success"`
		}
		if err != nil || len(raw) > 16384 || len(raw) > 0 && (common.Unmarshal(raw, &body) != nil || body.Error != nil || body.Success != nil && !*body.Success) {
			return http.StatusBadGateway
		}
		return 200
	case 409, 429:
		return res.StatusCode
	default:
		return http.StatusBadGateway
	}
}

func Delete(c *gin.Context) {
	deleteTask(c, cancelQueued)
}

func deleteTask(c *gin.Context, cancel func(context.Context, *model.Task, string) int) {
	o, task, ok := customerTask(c)
	if !ok {
		return
	}
	state, _ := orderState(task, o)
	row := model.DB.WithContext(c.Request.Context()).Model(&order{}).Where("task_id = ? AND owner_id = ? AND hidden_at IS NULL", o.TaskID, o.OwnerID)
	switch state {
	case "running":
		reject(c, 409, "InvalidAction.RunningTaskDeletion", "A running task cannot be deleted.")
		return
	case "queued":
		if o.CancelAcceptedAt == nil {
			switch cancel(c.Request.Context(), task, *o.OfficialID) {
			case http.StatusOK:
				// Ack survives client disconnect. The shared worker alone finalizes
				// the job and settles/refunds the actual upstream outcome.
				ctx, stop := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 5*time.Second)
				defer stop()
				if err := row.WithContext(ctx).Where("cancel_accepted_at IS NULL").Update("cancel_accepted_at", time.Now().UTC()).Error; err != nil {
					reject(c, 503, "ServiceUnavailable", "The cancellation could not be confirmed.")
					return
				}
			case 409:
				reject(c, 409, "InvalidAction.RunningTaskDeletion", "The task can no longer be cancelled.")
				return
			case 429:
				reject(c, 429, "TooManyRequests", "The rate limit was reached. Retry later.")
				return
			default:
				reject(c, 503, "ServiceUnavailable", "The cancellation could not be confirmed.")
				return
			}
		}
	default:
		// Hide the finished record from public polling and listings. Accounting,
		// receipts, idempotency and in-flight callbacks keep their original rows.
		result := row.Update("hidden_at", time.Now().UTC())
		if result.Error != nil {
			reject(c, 503, "ServiceUnavailable", "The task could not be deleted.")
			return
		}
		if result.RowsAffected == 0 {
			reject(c, 404, "NotFound", "The requested task was not found.")
			return
		}
	}
	respond(c, 200, gin.H{})
}
