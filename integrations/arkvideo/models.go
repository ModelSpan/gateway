package arkvideo

import (
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/billing_setting"
	"github.com/gin-gonic/gin"
)

// Models lists the Seedance versions actually routed and priced for the caller.
// Internal billing aliases never appear in the Ark catalog.
func Models(c *gin.Context) {
	models := []gin.H{}
	if _, installed := jsplugin.DefaultRegistry.Get(pluginKey); !installed {
		respond(c, http.StatusOK, gin.H{"object": "list", "data": models})
		return
	}
	group := common.GetContextKeyString(c, constant.ContextKeyUsingGroup)
	groups := []string{group}
	if group == "auto" {
		groups = service.GetRequestAutoGroups(c, common.GetContextKeyString(c, constant.ContextKeyUserGroup))
	}
	constraints := service.GetChannelConstraints(c)
	pin, pinned, _ := constraints.ResolvedPin()
	filters := append([]dto.ChannelFilter{{Kind: dto.FilterTaskPluginIdentity, TaskPluginKey: pluginKey}}, constraints.Filters...)
	for _, alias := range []string{"seedance-2-5", "seedance-2-0"} {
		id := OfficialModel(alias)
		if !tokenAllows(c, alias) {
			continue
		}
		if _, _, priced := billing_setting.ResolveTaskBillingExpr(pluginKey, alias, id); !priced {
			continue
		}
		for _, group := range groups {
			var channel *model.Channel
			var err error
			if pinned {
				if !model.IsChannelEnabledForGroupModel(group, alias, pin.ChannelId) {
					continue
				}
				channel, err = model.CacheGetChannel(pin.ChannelId)
			} else {
				channel, err = model.GetRandomSatisfiedChannel(group, alias, 0, filters)
			}
			if err != nil {
				reject(c, http.StatusServiceUnavailable, "ServiceUnavailable", "The model catalog is temporarily unavailable.")
				return
			}
			if channel == nil || channel.Status != common.ChannelStatusEnabled {
				continue
			}
			if matches, _ := model.ChannelSatisfiesFilters(channel, alias, filters); !matches {
				continue
			}
			i := strings.LastIndexByte(id, '-')
			models = append(models, gin.H{"id": id, "object": "model", "name": id[:i], "version": id[i+1:], "domain": "VideoGeneration", "status": "Published"})
			break
		}
	}
	respond(c, http.StatusOK, gin.H{"object": "list", "data": models})
}
