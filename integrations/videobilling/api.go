package videobilling

import (
	"errors"
	"math"
	"net/http"
	"regexp"
	"strconv"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/integrations/arkvideo"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var publicTaskID = regexp.MustCompile(`^task_[A-Za-z0-9]{1,186}$`)

type usage struct {
	TaskID          string  `json:"task_id"`
	Model           string  `json:"model"`
	TaskStatus      string  `json:"task_status"`
	BillingStatus   string  `json:"billing_status"`
	CreatedAt       int64   `json:"created_at"`
	CompletedAt     int64   `json:"completed_at,omitempty"`
	Currency        string  `json:"currency"`
	PrechargedQuota *int    `json:"precharged_quota"`
	ChargedQuota    *int    `json:"charged_quota"`
	RefundedQuota   *int    `json:"refunded_quota"`
	PrechargedUSD   *string `json:"precharged_usd"`
	ChargedUSD      *string `json:"charged_usd"`
	RefundedUSD     *string `json:"refunded_usd"`
}

func Register(engine *gin.Engine) {
	group := engine.Group("/v1/billing/usage", middleware.RouteTag("relay"), func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		c.Next()
	}, middleware.TokenAuthReadOnly(), middleware.UserCriticalRateLimit("video_billing"))
	group.GET("", list)
	group.GET("/:task_id", detail)
}

func billingError(c *gin.Context, status int, code, message string) {
	c.AbortWithStatusJSON(status, gin.H{"error": gin.H{"code": code, "message": message, "type": "modelspan_billing_error"}})
}

// The billing view is scoped by the task's original API key and public submission route.
func videoTasks(c *gin.Context) *gorm.DB {
	token, path := jsonText("private_data", "$.token_id", "->>'token_id'"), jsonText("private_data", "$.execution.request_path", "#>>'{execution,request_path}'")
	return model.DB.WithContext(c.Request.Context()).Model(&model.Task{}).
		Where("user_id = ? AND "+token+" = ?", c.GetInt("id"), strconv.Itoa(c.GetInt("token_id"))).
		Where("("+path+" IN ? OR "+path+" LIKE ?)",
			[]string{"/v1/videos", "/v1/video/generations", arkvideo.Path}, "/v1/videos/%/remix")
}

func jsonText(column, path, postgresOperator string) string {
	switch common.MainDatabaseType() {
	case common.DatabaseTypePostgreSQL:
		return "(" + column + postgresOperator + ")"
	case common.DatabaseTypeMySQL:
		return "JSON_UNQUOTE(JSON_EXTRACT(" + column + ", '" + path + "'))"
	default:
		return "CAST(json_extract(" + column + ", '" + path + "') AS TEXT)"
	}
}

func boundedQueryInt(c *gin.Context, name string, fallback, minValue, maxValue int64) (int64, bool) {
	raw, found := c.GetQuery(name)
	if !found {
		return fallback, true
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	return value, err == nil && value >= minValue && value <= maxValue
}

func list(c *gin.Context) {
	page, validPage := boundedQueryInt(c, "page", 1, 1, math.MaxInt32/100)
	pageSize, validSize := boundedQueryInt(c, "page_size", 20, 1, 100)
	start, validStart := boundedQueryInt(c, "start_time", 0, 0, math.MaxInt64)
	end, validEnd := boundedQueryInt(c, "end_time", math.MaxInt64, 1, math.MaxInt64)
	modelName := c.Query("model")
	if !validPage || !validSize || !validStart || !validEnd || start >= end || len(modelName) > 255 {
		billingError(c, http.StatusBadRequest, "invalid_billing_query", "Check the pagination, model, and Unix timestamp filters")
		return
	}
	tasks := videoTasks(c)
	if start != 0 {
		tasks = tasks.Where("created_at >= ?", start)
	}
	if end != math.MaxInt64 {
		tasks = tasks.Where("created_at < ?", end)
	}
	if modelName != "" {
		source := jsonText("properties", "$.origin_model_name", "->>'origin_model_name'")
		if arkvideo.IsOfficialModel(modelName) {
			path := jsonText("private_data", "$.execution.request_path", "#>>'{execution,request_path}'")
			mapped := jsonText("properties", "$.upstream_model_name", "->>'upstream_model_name'")
			receipt := jsonText("data", "$.model", "->>'model'")
			tasks = tasks.Where("("+source+" = ? OR ("+source+" = ? AND "+path+" = ? AND ("+mapped+" = ? OR "+receipt+" = ?)))",
				modelName, arkvideo.ModelFamily(modelName), arkvideo.Path, modelName, modelName)
		} else {
			tasks = tasks.Where(source+" = ?", modelName)
		}
	}
	var total int64
	var rows []model.Task
	if err := tasks.Count(&total).Error; err != nil {
		billingError(c, http.StatusInternalServerError, "billing_unavailable", "Could not read video billing")
		return
	}
	offset := (page - 1) * pageSize
	if offset < total {
		if err := tasks.Order("created_at DESC, id DESC").Offset(int(offset)).Limit(int(pageSize)).Find(&rows).Error; err != nil {
			billingError(c, http.StatusInternalServerError, "billing_unavailable", "Could not read video billing")
			return
		}
	}
	items, err := readUsage(c, rows)
	if err != nil {
		billingError(c, http.StatusInternalServerError, "billing_unavailable", "Could not read video billing")
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": gin.H{"items": items, "page": page, "page_size": pageSize, "total": total}})
}

func detail(c *gin.Context) {
	taskID := c.Param("task_id")
	if !publicTaskID.MatchString(taskID) {
		local, err := arkvideo.LocalTaskID(model.DB.WithContext(c.Request.Context()), c.GetInt("id"), taskID)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				billingError(c, 404, "billing_not_found", "Video billing record not found")
			} else {
				billingError(c, 500, "billing_unavailable", "Could not read video billing")
			}
			return
		}
		taskID = local
	}
	var task model.Task
	err := videoTasks(c).Where("task_id = ?", taskID).First(&task).Error
	if errors.Is(err, gorm.ErrRecordNotFound) || (err == nil && task.TaskID != taskID) {
		billingError(c, http.StatusNotFound, "billing_not_found", "Video billing record not found")
		return
	}
	if err != nil {
		billingError(c, http.StatusInternalServerError, "billing_unavailable", "Could not read video billing")
		return
	}
	items, err := readUsage(c, []model.Task{task})
	if err != nil {
		billingError(c, http.StatusInternalServerError, "billing_unavailable", "Could not read video billing")
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": items[0]})
}

type postedUsage struct {
	precharged *int
	adjusted   *int
	refunded   *int
}

func readUsage(c *gin.Context, tasks []model.Task) ([]usage, error) {
	posted := make(map[string]postedUsage, len(tasks))
	matches := make([]clause.Expression, 0, len(tasks))
	for _, task := range tasks {
		if !publicTaskID.MatchString(task.TaskID) {
			continue
		}
		posted[task.TaskID] = postedUsage{}
		matches = append(matches, clause.Expr{SQL: "other LIKE ?", Vars: []any{`%"task_id":"` + task.TaskID + `"%`}})
	}
	if len(matches) != 0 {
		var logs []model.Log
		err := model.LOG_DB.WithContext(c.Request.Context()).Model(&model.Log{}).Select("type", "quota", "other").
			Where("user_id = ? AND token_id = ? AND type IN ?", c.GetInt("id"), c.GetInt("token_id"), []int{model.LogTypeConsume, model.LogTypeRefund}).
			Where(clause.Or(matches...)).Order("created_at, id").Find(&logs).Error
		if err != nil {
			return nil, err
		}
		for _, row := range logs {
			var info struct {
				TaskID      string `json:"task_id"`
				IsTask      bool   `json:"is_task"`
				RequestPath string `json:"request_path"`
				PreConsumed *int   `json:"pre_consumed_quota"`
				Actual      *int   `json:"actual_quota"`
			}
			if row.Quota < 0 || common.UnmarshalJsonStr(row.Other, &info) != nil || !info.IsTask {
				continue
			}
			record, ok := posted[info.TaskID]
			if !ok {
				continue
			}
			switch {
			case info.Actual != nil && *info.Actual >= 0:
				record.adjusted = info.Actual
				if record.precharged == nil && info.PreConsumed != nil && *info.PreConsumed >= 0 {
					record.precharged = info.PreConsumed
				}
			case row.Type == model.LogTypeRefund:
				record.refunded = &row.Quota
			case info.RequestPath != "" && record.precharged == nil:
				record.precharged = &row.Quota
			}
			posted[info.TaskID] = record
		}
	}

	items := make([]usage, 0, len(tasks))
	for _, task := range tasks {
		items = append(items, taskUsage(task, posted[task.TaskID]))
	}
	return items, nil
}

func taskUsage(task model.Task, record postedUsage) usage {
	item := usage{
		TaskID: task.TaskID, Model: task.Properties.OriginModelName, TaskStatus: task.Status.ToVideoStatus(),
		BillingStatus: "pending", CreatedAt: task.CreatedAt, CompletedAt: task.FinishTime,
		Currency: "USD", PrechargedQuota: record.precharged,
	}
	if x := task.PrivateData.Execution; x != nil && x.RequestPath == arkvideo.Path {
		item.TaskID = arkvideo.OfficialTaskID(&task)
		if id := arkvideo.TaskModel(&task); id != "" {
			item.Model = id
		}
	}
	switch task.Status {
	case model.TaskStatusSuccess:
		if record.adjusted != nil {
			item.ChargedQuota = record.adjusted
		} else if record.precharged != nil && task.Quota >= 0 {
			item.ChargedQuota = &task.Quota
		}
		item.BillingStatus = "unknown"
		if item.ChargedQuota != nil {
			item.BillingStatus = "settled"
			if record.precharged != nil {
				refunded := max(*record.precharged-*item.ChargedQuota, 0)
				item.RefundedQuota = &refunded
			}
		}
	case model.TaskStatusFailure:
		zero := 0
		switch {
		case record.refunded != nil:
			item.BillingStatus = "refunded"
			item.ChargedQuota, item.RefundedQuota = &zero, record.refunded
		case task.Quota > 0:
			item.BillingStatus = "refund_pending"
		case task.Quota == 0 && record.precharged != nil:
			item.BillingStatus = "settled"
			item.ChargedQuota, item.RefundedQuota = &zero, record.precharged
			if *record.precharged > 0 {
				item.BillingStatus = "refunded"
			}
		default:
			item.BillingStatus = "unknown"
		}
	case model.TaskStatusUnknown:
		item.BillingStatus = "unknown"
	}
	if billing := task.PrivateData.BillingContext; billing != nil && billing.TieredSnapshot != nil {
		unit := billing.TieredSnapshot.QuotaPerUnit
		if unit > 0 && !math.IsInf(unit, 0) {
			rate := decimal.NewFromFloat(unit)
			item.PrechargedUSD = usageUSD(item.PrechargedQuota, rate)
			item.ChargedUSD = usageUSD(item.ChargedQuota, rate)
			item.RefundedUSD = usageUSD(item.RefundedQuota, rate)
		}
	}
	return item
}

func usageUSD(quota *int, rate decimal.Decimal) *string {
	if quota == nil {
		return nil
	}
	value := decimal.NewFromInt(int64(*quota)).DivRound(rate, 12).String()
	return &value
}
