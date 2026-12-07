package arkvideo

import (
	"net/http/httptest"
	"os"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/setting/billing_setting"
	"github.com/QuantumNous/new-api/setting/config"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestArkModelsShowsOnlyPricedAuthorizedVideoVersions(t *testing.T) {
	db := arkTestDB(t, sqlite.Open(":memory:"))
	oldDB, oldCache, oldRegistry := model.DB, common.MemoryCacheEnabled, jsplugin.DefaultRegistry
	model.DB, common.MemoryCacheEnabled, jsplugin.DefaultRegistry = db, true, jsplugin.NewRegistry()
	t.Cleanup(func() {
		model.DB, common.MemoryCacheEnabled, jsplugin.DefaultRegistry = oldDB, oldCache, oldRegistry
		if oldDB != nil && oldCache {
			model.InitChannelCache()
		}
	})
	source, err := os.ReadFile("../tokenstack/plugin.js")
	require.NoError(t, err)
	_, err = jsplugin.DefaultRegistry.Register(string(source), jsplugin.Options{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.Channel{}, &model.Ability{}))
	setting := `{"task_plugin_key":"seedance-metered"}`
	ch := &model.Channel{Id: 71, Type: constant.ChannelTypeTaskPlugin, Name: "video", Status: common.ChannelStatusEnabled, Group: "test", Models: "seedance-2-0,seedance-2-5", Setting: &setting}
	require.NoError(t, db.Create(ch).Error)
	require.NoError(t, ch.AddAbilities(db))
	model.InitChannelCache()
	cfg := config.GlobalConfig.Get("billing_setting").(*billing_setting.BillingSetting)
	old := cfg.PluginBillingExpr
	t.Cleanup(func() { cfg.PluginBillingExpr = old })
	cfg.PluginBillingExpr = map[string]string{pluginKey + "::seedance-2-0": "1", pluginKey + "::seedance-2-5": "1"}
	engine := gin.New()
	group := "test"
	limits := map[string]bool{"doubao-seedance-2-0-260128": true}
	engine.GET("/api/v3/models", Envelope(), func(c *gin.Context) {
		common.SetContextKey(c, constant.ContextKeyUsingGroup, group)
		common.SetContextKey(c, constant.ContextKeyTokenModelLimitEnabled, true)
		common.SetContextKey(c, constant.ContextKeyTokenModelLimit, limits)
		c.Next()
	}, Models)
	get := func() string {
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, httptest.NewRequest("GET", "/api/v3/models", nil))
		require.Equal(t, 200, w.Code)
		return w.Body.String()
	}
	assert.JSONEq(t, `{"object":"list","data":[{"id":"doubao-seedance-2-0-260128","name":"doubao-seedance-2-0","version":"260128","domain":"VideoGeneration","status":"Published","object":"model"}]}`, get())
	group = "other"
	assert.JSONEq(t, `{"object":"list","data":[]}`, get())
	group = "test"
	delete(cfg.PluginBillingExpr, pluginKey+"::seedance-2-0")
	assert.JSONEq(t, `{"object":"list","data":[]}`, get())
}
