package videobilling

import (
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/integrations/arkvideo"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestVideoBilling(t *testing.T) {
	dialect := common.DatabaseTypeSQLite
	var driver gorm.Dialector = sqlite.Open(":memory:")
	versionQuery := "SELECT sqlite_version()"
	if dsn := os.Getenv("MODELSPAN_TEST_BILLING_MYSQL"); dsn != "" {
		dialect, driver, versionQuery = common.DatabaseTypeMySQL, mysql.Open(dsn), "SELECT VERSION()"
	}
	if dsn := os.Getenv("MODELSPAN_TEST_BILLING_POSTGRES"); dsn != "" {
		dialect, driver, versionQuery = common.DatabaseTypePostgreSQL, postgres.Open(dsn), "SHOW server_version"
	}
	db, err := gorm.Open(driver, &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	conn, err := db.DB()
	require.NoError(t, err)
	conn.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })
	var version string
	require.NoError(t, db.Raw(versionQuery).Scan(&version).Error)
	t.Logf("%s %s", dialect, version)
	require.NoError(t, db.AutoMigrate(&model.Task{}, &model.Log{}, &model.User{}, &model.Token{}))

	oldDB, oldLogDB := model.DB, model.LOG_DB
	oldRedis, oldMaster := common.RedisEnabled, common.IsMasterNode
	oldDialect, oldLogDialect := common.MainDatabaseType(), common.LogDatabaseType()
	model.DB, common.RedisEnabled, common.IsMasterNode = db, false, false
	common.SetMainDatabaseType(dialect)
	t.Setenv("LOG_SQL_DSN", "")
	t.Cleanup(func() {
		model.DB, common.RedisEnabled = oldDB, oldRedis
		common.SetMainDatabaseType(oldDialect)
		require.NoError(t, model.InitLogDB())
		model.LOG_DB, common.IsMasterNode = oldLogDB, oldMaster
		common.SetLogDatabaseType(oldLogDialect)
	})
	require.NoError(t, model.InitLogDB())
	for _, row := range []model.User{
		{Id: 11, Username: "video-owner", AffCode: "test-video-owner", Status: common.UserStatusEnabled},
		{Id: 12, Username: "video-other", AffCode: "test-video-other", Status: common.UserStatusEnabled},
	} {
		require.NoError(t, db.Create(&row).Error)
	}
	require.NoError(t, db.Create(&[]model.Token{
		{Id: 21, UserId: 11, Key: "billingOwner", Status: common.TokenStatusExhausted},
		{Id: 22, UserId: 11, Key: "billingSecond"},
		{Id: 23, UserId: 12, Key: "billingOther"},
		{Id: 24, UserId: 11, Key: "billingDisabled", Status: common.TokenStatusDisabled},
	}).Error)

	billing := &model.TaskBillingContext{TieredSnapshot: &billingexpr.BillingSnapshot{QuotaPerUnit: 500000}}
	for _, fixture := range []struct {
		id, path, name string
		token, quota   int
		created        int64
		status         model.TaskStatus
		billing        *model.TaskBillingContext
	}{
		{"task_Paid", "/v1/videos", "video-mini", 21, 125000, 100, model.TaskStatusSuccess, billing},
		{"task_Adjusted", "/v1/video/generations", "video-mini", 21, 60000, 200, model.TaskStatusSuccess, billing},
		{"task_Refunded", "/v1/videos/task_Paid/remix", "video-mini", 21, 0, 300, model.TaskStatusFailure, billing},
		{"task_RefundPending", "/v1/videos", "video-mini", 21, 25000, 400, model.TaskStatusFailure, billing},
		{"task_NoSnapshot", "/v1/videos", "video-fast", 21, 3000, 500, model.TaskStatusSuccess, nil},
		{"task_NoLedger", "/v1/videos", "video-fast", 21, 3000, 600, model.TaskStatusSuccess, billing},
		{"task_OtherKey", "/v1/videos", "video-mini", 22, 125000, 700, model.TaskStatusSuccess, billing},
		{"task_Image", "/v1/images/generations", "video-mini", 21, 125000, 800, model.TaskStatusSuccess, billing},
		{"task_Queued", "/v1/videos", "video-fast", 21, 50000, 900, model.TaskStatusQueued, billing},
		{"task_ArkNative", arkvideo.Path, "seedance-2-0", 21, 50000, 910, model.TaskStatusSuccess, billing},
		{"task_ArkLegacy", "/v1/videos", "seedance-2-0", 21, 50000, 920, model.TaskStatusSuccess, billing},
	} {
		task := model.Task{
			TaskID: fixture.id, UserId: 11, CreatedAt: fixture.created, Status: fixture.status, Quota: fixture.quota, ChannelId: 990,
			Properties: model.Properties{OriginModelName: fixture.name, UpstreamModelName: "private-model"},
			PrivateData: model.TaskPrivateData{TokenId: fixture.token, UpstreamTaskID: "private-task",
				Execution: &model.TaskExecutionSnapshot{RequestPath: fixture.path}, BillingContext: fixture.billing},
		}
		if fixture.path == arkvideo.Path {
			task.Data = []byte(`{"volc_task_id":"cgt-20261207163706-abcde","model":"doubao-seedance-2-0-260128"}`)
		}
		require.NoError(t, db.Create(&task).Error)
	}
	require.NoError(t, db.Create(&[]model.Log{
		{UserId: 11, TokenId: 21, Type: model.LogTypeConsume, Quota: 125000, Other: `{"task_id":"task_Paid","is_task":true,"request_path":"/v1/videos","private_key":"private-secret"}`},
		{UserId: 11, TokenId: 21, Type: model.LogTypeConsume, Quota: 100000, Other: `{"task_id":"task_Adjusted","is_task":true,"request_path":"/v1/video/generations"}`},
		{UserId: 11, TokenId: 21, Type: model.LogTypeRefund, Quota: 40000, Other: `{"task_id":"task_Adjusted","is_task":true,"pre_consumed_quota":100000,"actual_quota":60000}`},
		{UserId: 11, TokenId: 21, Type: model.LogTypeConsume, Quota: 12000, Other: `{"task_id":"task_Refunded","is_task":true,"request_path":"/v1/videos/task_Paid/remix"}`},
		{UserId: 11, TokenId: 21, Type: model.LogTypeRefund, Quota: 12000, Other: `{"task_id":"task_Refunded","is_task":true}`},
		{UserId: 11, TokenId: 21, Type: model.LogTypeConsume, Quota: 25000, Other: `{"task_id":"task_RefundPending","is_task":true,"request_path":"/v1/videos"}`},
		{UserId: 11, TokenId: 21, Type: model.LogTypeConsume, Quota: 3000, Other: `{"task_id":"task_NoSnapshot","is_task":true,"request_path":"/v1/videos"}`},
		{UserId: 11, TokenId: 22, Type: model.LogTypeRefund, Quota: 25000, Other: `{"task_id":"task_RefundPending","is_task":true}`},
		{UserId: 11, TokenId: 21, Type: model.LogTypeConsume, Quota: 50000, Other: `{"task_id":"task_Queued","is_task":true,"request_path":"/v1/videos"}`},
	}).Error)

	api := gin.New()
	Register(api)
	request := func(path, token string, status int, data any) {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/v1/billing/usage"+path, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer sk-"+token)
		}
		api.ServeHTTP(rec, req)
		require.Equal(t, status, rec.Code, rec.Body.String())
		assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
		assert.NotContains(t, rec.Body.String(), "private-")
		assert.NotContains(t, rec.Body.String(), "channel_id")
		if data != nil {
			var response struct {
				Data any `json:"data"`
			}
			response.Data = data
			require.NoError(t, common.Unmarshal(rec.Body.Bytes(), &response))
		}
	}
	var result usage
	request("/task_Paid", "billingOwner", http.StatusOK, &result)
	assert.Equal(t, "settled", result.BillingStatus)
	require.NotNil(t, result.ChargedUSD)
	assert.Equal(t, "0.25", *result.ChargedUSD)

	var page struct {
		Items []usage `json:"items"`
		Page  int     `json:"page"`
		Total int     `json:"total"`
	}
	request("?model=video-mini&start_time=100&end_time=400&page_size=2", "billingOwner", http.StatusOK, &page)
	assert.Equal(t, 3, page.Total)
	require.Len(t, page.Items, 2)
	assert.Equal(t, "task_Refunded", page.Items[0].TaskID)
	assert.Equal(t, "refunded", page.Items[0].BillingStatus)
	require.NotNil(t, page.Items[0].RefundedQuota)
	assert.Equal(t, 12000, *page.Items[0].RefundedQuota)
	assert.Equal(t, "task_Adjusted", page.Items[1].TaskID)
	require.NotNil(t, page.Items[1].ChargedQuota)
	require.NotNil(t, page.Items[1].RefundedQuota)
	assert.Equal(t, 60000, *page.Items[1].ChargedQuota)
	assert.Equal(t, 40000, *page.Items[1].RefundedQuota)
	request("?model=video-mini&start_time=100&end_time=400&page_size=2&page=2", "billingOwner", http.StatusOK, &page)
	assert.Equal(t, 2, page.Page)
	require.Len(t, page.Items, 1)
	assert.Equal(t, "task_Paid", page.Items[0].TaskID)
	request("?model=video-mini&start_time=100&end_time=400&page_size=2&page=3", "billingOwner", http.StatusOK, &page)
	assert.NotNil(t, page.Items)
	assert.Empty(t, page.Items)
	request("?model=doubao-seedance-2-0-260128", "billingOwner", http.StatusOK, &page)
	require.Len(t, page.Items, 1)
	assert.Equal(t, "cgt-20261207163706-abcde", page.Items[0].TaskID)
	assert.Equal(t, "doubao-seedance-2-0-260128", page.Items[0].Model)
	request("?model=seedance-2-0", "billingOwner", http.StatusOK, &page)
	require.Len(t, page.Items, 2)
	assert.Equal(t, "seedance-2-0", page.Items[0].Model)
	assert.Equal(t, "task_ArkLegacy", page.Items[0].TaskID)

	request("/task_NoSnapshot", "billingOwner", http.StatusOK, &result)
	require.NotNil(t, result.ChargedQuota)
	assert.Equal(t, 3000, *result.ChargedQuota)
	assert.Nil(t, result.ChargedUSD)
	request("/task_NoLedger", "billingOwner", http.StatusOK, &result)
	assert.Equal(t, "unknown", result.BillingStatus)
	assert.Nil(t, result.ChargedQuota)
	request("/task_RefundPending", "billingOwner", http.StatusOK, &result)
	assert.Equal(t, "refund_pending", result.BillingStatus)
	assert.Nil(t, result.RefundedQuota)
	request("/task_Queued", "billingOwner", http.StatusOK, &result)
	assert.Equal(t, "pending", result.BillingStatus)
	assert.Nil(t, result.ChargedQuota)
	request("/task_Paid", "billingSecond", http.StatusNotFound, nil)
	request("/task_Paid", "billingOther", http.StatusNotFound, nil)
	request("/task_paid", "billingOwner", http.StatusNotFound, nil)
	request("/task_Image", "billingOwner", http.StatusNotFound, nil)
	request("", "", http.StatusUnauthorized, nil)
	request("", "billingDisabled", http.StatusUnauthorized, nil)
	request("?page_size=101", "billingOwner", http.StatusBadRequest, nil)
}
