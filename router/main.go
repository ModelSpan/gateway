package router

import (
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/integrations/arkvideo"
	"github.com/QuantumNous/new-api/integrations/seedanceassets"
	"github.com/QuantumNous/new-api/middleware"

	"github.com/gin-gonic/gin"
)

func SetRouter(router *gin.Engine, assets WebAssets) {
	if err := seedanceassets.Register(router); err != nil {
		common.FatalLog(err)
	}
	SetApiRouter(router)
	SetDashboardRouter(router)
	SetRelayRouter(router)
	SetTaskPluginProtocolRouter(router)
	SetVideoRouter(router)
	if err := setArkVideoRouter(router); err != nil {
		common.FatalLog(err)
	}
	SetTaskRouter(router)
	pluginDispatcher := SetPluginRouter(router)
	frontendBaseUrl := os.Getenv("FRONTEND_BASE_URL")
	if common.IsMasterNode && frontendBaseUrl != "" {
		frontendBaseUrl = ""
		common.SysLog(common.LogText("FRONTEND_BASE_URL is ignored on master node"))
	}
	if frontendBaseUrl == "" {
		SetWebRouter(router, assets, pluginDispatcher)
	} else {
		frontendBaseUrl = strings.TrimSuffix(frontendBaseUrl, "/")
		router.NoRoute(
			pluginDispatcher,
			middleware.RouteTag("web"),
			middleware.AccessTokenAudit(),
			func(c *gin.Context) {
				c.Redirect(http.StatusMovedPermanently, fmt.Sprintf("%s%s", frontendBaseUrl, c.Request.RequestURI))
			},
		)
	}
}

func setArkVideoRouter(engine *gin.Engine) error {
	if err := arkvideo.Start(); err != nil {
		return err
	}
	// Authenticate the original Ark URL and run the regular video stack after
	// the bridge translates the request. Other models keep their native routes.
	create := []gin.HandlerFunc{arkvideo.SelectRoute(defaultPluginDispatcher.dispatch), middleware.RouteTag("relay"), arkvideo.Envelope(), middleware.TokenAuth(), arkvideo.Submit()}
	engine.POST(arkvideo.Path, append(create, videoSubmitHandlers()...)...)
	engine.GET(arkvideo.Path+"/:task_id", arkvideo.SelectRoute(defaultPluginDispatcher.dispatch), middleware.RouteTag("relay"), arkvideo.Envelope(), middleware.TokenAuth(), arkvideo.Query)
	engine.GET("/api/v3/models", middleware.RouteTag("relay"), arkvideo.Envelope(), middleware.TokenAuth(), arkvideo.Models)
	manage := engine.Group(arkvideo.Path, middleware.RouteTag("relay"), arkvideo.Envelope(), middleware.TokenAuth())
	manage.GET("", arkvideo.List)
	manage.DELETE("/:task_id", arkvideo.Delete)
	return nil
}
