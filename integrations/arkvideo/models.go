package arkvideo

import (
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/billing_setting"
	"github.com/gin-gonic/gin"
)

// Models lists the public Ark IDs enabled and priced on this customer's routes.
func Models(c *gin.Context) {
	models := []gin.H{}
	plugin, installed := jsplugin.DefaultRegistry.Get(pluginKey)
	if !installed {
		respond(c, http.StatusOK, gin.H{"object": "list", "data": models})
		return
	}
	routes, err := configuredVideoRoutes(c, "")
	if err != nil {
		reject(c, http.StatusServiceUnavailable, "ServiceUnavailable", "The model catalog is temporarily unavailable.")
		return
	}
	filters := append([]dto.ChannelFilter{{Kind: dto.FilterTaskPluginIdentity, TaskPluginKey: pluginKey}}, service.GetChannelConstraints(c).Filters...)
	seen := make(map[string]bool)
	mappingContext := &gin.Context{}
	for _, route := range routes {
		id := route.PublicModel
		if seen[id] || !IsOfficialModel(id) || !tokenAllows(c, id) {
			continue
		}
		if ok, _ := model.ChannelSatisfiesFilters(&route.Channel, id, filters); !ok {
			continue
		}
		// Use the same redirect chain and price lookup as RelayTaskSubmit.
		// A malformed route cannot hide a valid route to the same public ID.
		info := relaycommon.RelayInfo{OriginModelName: id, ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: id}}
		common.SetContextKey(mappingContext, constant.ContextKeyChannelModelMapping, route.GetModelMapping())
		if err := helper.ModelMappedHelper(mappingContext, &info, nil); err != nil || !compatibleModelTarget(id, info.UpstreamModelName) {
			continue
		}
		expr, overridden, priced := billing_setting.ResolveTaskBillingExpr(pluginKey, id, info.UpstreamModelName)
		schema, _ := plugin.Meta.UsageForModels(info.UpstreamModelName, id)
		if !priced || !billing_setting.TaskPriceExpr(expr, overridden, plugin.Meta.RelaysModel(id)) || !billing_setting.TaskExprCompatible(expr, schema) {
			continue
		}

		seen[id] = true
		i := strings.LastIndexByte(id, '-')
		models = append(models, gin.H{"id": id, "object": "model", "name": id[:i], "version": id[i+1:], "domain": "VideoGeneration", "status": "Published"})
	}
	respond(c, http.StatusOK, gin.H{"object": "list", "data": models})
}

type configuredVideoRoute struct {
	model.Channel `gorm:"embedded"`
	PublicModel   string
}

// configuredVideoRoutes uses only the public routing metadata of the current
// token's groups and pin. Credentials are never read by catalog or handoff.
func configuredVideoRoutes(c *gin.Context, name string) ([]configuredVideoRoute, error) {
	group := common.GetContextKeyString(c, constant.ContextKeyUsingGroup)
	groups := []string{group}
	if group == "auto" {
		groups = service.GetRequestAutoGroups(c, common.GetContextKeyString(c, constant.ContextKeyUserGroup))
	}
	query := model.DB.WithContext(c.Request.Context()).Table("abilities").
		Select("abilities.model AS public_model, channels.id, channels.type, channels.setting, channels.settings, channels.model_mapping").
		Joins("JOIN channels ON channels.id = abilities.channel_id").
		Where(map[string]any{"abilities.group": groups, "abilities.enabled": true, "channels.status": common.ChannelStatusEnabled})
	if name == "" {
		query = query.Where("abilities.model LIKE ?", "doubao-seedance-%")
	} else {
		query = query.Where("abilities.model = ?", name)
	}
	if pin, pinned, _ := service.GetChannelConstraints(c).ResolvedPin(); pinned {
		query = query.Where("abilities.channel_id = ?", pin.ChannelId)
	}
	var routes []configuredVideoRoute
	err := query.Order("abilities.model").Scan(&routes).Error
	return routes, err
}

// UseNativeFallback lets a different installed native plugin retain its
// configured customer routes when no metered channel offers the public ID.
func UseNativeFallback(c *gin.Context, name string) (bool, error) {
	generation := jsplugin.DefaultRegistry.Generation()
	var native []dto.ChannelFilter
	for _, binding := range generation.LookupDeclaredRoutes(http.MethodPost, Path) {
		if binding.Plugin.Meta.Key == pluginKey || binding.Route.Type != jsplugin.RouteTypeSubmit {
			continue
		}
		models := binding.Route.Models
		if len(models) == 0 {
			models = binding.Plugin.Meta.Models
		}
		if _, _, ok := model.ResolveTaskPluginModel(generation, name, models); ok {
			native = append(native, dto.ChannelFilter{Kind: dto.FilterTaskPluginIdentity, TaskPluginKey: binding.Plugin.Meta.Key, TaskPluginChannelTypes: binding.Plugin.Meta.ChannelTypes})
		}
	}
	if len(native) == 0 || !tokenAllows(c, name) {
		return false, nil
	}
	routes, err := configuredVideoRoutes(c, name)
	if err != nil {
		return false, err
	}
	available := false
	for _, route := range routes {
		if ok, _ := model.ChannelSatisfiesFilters(&route.Channel, name, service.GetChannelConstraints(c).Filters); !ok {
			continue
		}
		if ok, _ := model.ChannelSatisfiesFilters(&route.Channel, name, []dto.ChannelFilter{{Kind: dto.FilterTaskPluginIdentity, TaskPluginKey: pluginKey}}); ok {
			return false, nil
		}
		for _, filter := range native {
			if ok, _ := model.ChannelSatisfiesFilters(&route.Channel, name, []dto.ChannelFilter{filter}); ok {
				available = true
				break
			}
		}
	}
	return available, nil
}
