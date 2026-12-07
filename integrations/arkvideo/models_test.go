package arkvideo

import (
	"io"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/service"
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
	const id20 = "doubao-seedance-2-0-260128"
	const id25 = "doubao-seedance-2-5-260628"
	const later = "doubao-seedance-2-5-261201"
	const fast = "doubao-seedance-2-0-fast-260128"
	const mini = "doubao-seedance-2-0-mini-260615"
	const flash = "doubao-seedance-2-5-flash-261115"
	const wrong = "doubao-seedance-2-5-flash-270101"
	setting := `{"task_plugin_key":"seedance-metered"}`
	otherPlugin := `{"task_plugin_key":"other-plugin"}`
	mapping := `{"doubao-seedance-2-0-260128":"legacy-20","legacy-20":"seedance-2-0","doubao-seedance-2-0-fast-260128":"seedance-2-0-fast","doubao-seedance-2-5-flash-270101":"seedance-2-5"}`
	ch := &model.Channel{Id: 71, Type: constant.ChannelTypeTaskPlugin, Name: "video", Status: common.ChannelStatusEnabled, Group: "test", Models: strings.Join([]string{id20, id25, fast, mini, flash, wrong, "seedance-2-0"}, ","), Setting: &setting, ModelMapping: &mapping}
	for _, channel := range []*model.Channel{
		ch,
		{Id: 72, Type: constant.ChannelTypeTaskPlugin, Status: common.ChannelStatusEnabled, Group: "test", Models: later, Setting: &otherPlugin},
		{Id: 73, Type: constant.ChannelTypeTaskPlugin, Status: common.ChannelStatusManuallyDisabled, Group: "test", Models: later, Setting: &setting},
	} {
		require.NoError(t, db.Create(channel).Error)
		require.NoError(t, channel.AddAbilities(db))
	}
	model.InitChannelCache()
	cfg := config.GlobalConfig.Get("billing_setting").(*billing_setting.BillingSetting)
	old := cfg.PluginBillingExpr
	t.Cleanup(func() { cfg.PluginBillingExpr = old })
	const price = `u("tokens") * 3`
	cfg.PluginBillingExpr = map[string]string{
		pluginKey + "::seedance-2-0": price, pluginKey + "::" + id25: price, pluginKey + "::" + later: price,
		pluginKey + "::seedance-2-0-fast": price, pluginKey + "::" + flash: price, pluginKey + "::" + wrong: price,
	}
	engine := gin.New()
	group := "test"
	limits := map[string]bool{id20: true}
	engine.GET("/api/v3/models", Envelope(), func(c *gin.Context) {
		common.SetContextKey(c, constant.ContextKeyUsingGroup, group)
		common.SetContextKey(c, constant.ContextKeyTokenModelLimitEnabled, limits != nil)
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
	limits = nil
	catalog := get()
	assert.Contains(t, catalog, id20)
	assert.Contains(t, catalog, id25)
	assert.Contains(t, catalog, fast)
	assert.Contains(t, catalog, flash)
	assert.NotContains(t, catalog, mini)
	assert.NotContains(t, catalog, wrong)
	cfg.PluginBillingExpr[pluginKey+"::"+mini] = price
	assert.Contains(t, get(), mini)
	assert.NotContains(t, catalog, later)
	assert.NotContains(t, catalog, `"id":"seedance-2-0"`)

	// Editing the target removes a version whose only price belonged to the
	// old target. Publishing a new public version needs no gateway restart.
	mapping = `{"doubao-seedance-2-0-260128":"ep-changed"}`
	ch.Models = id20 + "," + later
	require.NoError(t, db.Model(ch).Updates(map[string]any{"models": ch.Models, "model_mapping": mapping}).Error)
	require.NoError(t, ch.UpdateAbilities(db))
	model.InitChannelCache()
	assert.JSONEq(t, `{"object":"list","data":[{"id":"doubao-seedance-2-5-261201","name":"doubao-seedance-2-5","version":"261201","domain":"VideoGeneration","status":"Published","object":"model"}]}`, get())
	cfg.PluginBillingExpr[pluginKey+"::ep-changed"] = price
	assert.Contains(t, get(), id20)
	limits = map[string]bool{id25: true}
	assert.JSONEq(t, `{"object":"list","data":[]}`, get())

	// The stock Doubao plugin claims the same POST path and both published IDs.
	// Its own customers must keep their native route after enabling the bridge.
	native, err := os.ReadFile("../../plugins/tasks/doubao/plugin.js")
	require.NoError(t, err)
	_, err = jsplugin.DefaultRegistry.Register(string(native), jsplugin.Options{})
	require.NoError(t, err)
	direct := &model.Channel{Id: 74, Type: constant.ChannelTypeVolcEngine, Status: common.ChannelStatusEnabled, Group: "test,native-only", Models: id20 + "," + id25}
	require.NoError(t, db.Create(direct).Error)
	require.NoError(t, direct.AddAbilities(db))
	model.InitChannelCache()
	for _, tc := range []struct {
		group string
		id    string
		pin   int
		want  bool
	}{
		{"test", id20, 0, false},
		{"test", id25, 0, true},
		{"native-only", id20, 0, true},
		{"other", id25, 0, false},
		{"test", id20, direct.Id, true},
		{"native-only", id20, ch.Id, false},
		{"test", later, 0, false},
	} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", Path, nil)
		common.SetContextKey(c, constant.ContextKeyUsingGroup, tc.group)
		if tc.pin > 0 {
			service.GetChannelConstraints(c).AddPin(dto.ChannelPin{ChannelId: tc.pin})
		}
		fallback, err := UseNativeFallback(c, tc.id)
		require.NoError(t, err)
		assert.Equal(t, tc.want, fallback, "%s %s pin=%d", tc.group, tc.id, tc.pin)
	}
	// The handoff happens after authentication. Its response must reach the
	// client unchanged, and its dispatcher must receive the original body.
	publicBody := `{"model":"` + id20 + `","content":[{"type":"text","text":"rain"}]}`
	engine.POST(Path, func(c *gin.Context) { defer common.CleanupBodyStorage(c); c.Next() }, SelectRoute(func(c *gin.Context) {
		raw, err := io.ReadAll(c.Request.Body)
		require.NoError(t, err)
		assert.JSONEq(t, publicBody, string(raw))
		c.JSON(202, gin.H{"id": "native-dispatch"})
	}), Envelope(), func(c *gin.Context) {
		c.Set("id", 100)
		common.SetContextKey(c, constant.ContextKeyUsingGroup, "native-only")
		c.Next()
	}, Submit())
	w := httptest.NewRecorder()
	req := httptest.NewRequest("POST", Path, strings.NewReader(publicBody))
	req.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(w, req)
	assert.Equal(t, 202, w.Code)
	assert.JSONEq(t, `{"id":"native-dispatch"}`, w.Body.String())

}
