package arkvideo

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/render"
	"gorm.io/gorm"
)

// Other installed plugins may already serve this path. Keep their models and
// task_* queries in their original native dispatcher.
func SelectRoute(fallback gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Method == http.MethodGet {
			if officialTaskID.MatchString(c.Param("task_id")) {
				c.Next()
				return
			}
		} else if _, active := jsplugin.DefaultRegistry.Get(pluginKey); active {
			var identity struct {
				Model string `json:"model"`
			}
			if err := common.UnmarshalBodyReusable(c, &identity); err == nil && ModelFamily(identity.Model) != "" {
				c.Next()
				if !c.GetBool(nativeFallbackKey) {
					return
				}
			}
		}
		// The native dispatcher serves from a separate gin context and must see
		// the original, rewindable request. It owns auth and error presentation.
		c.Abort()
		fallback(c)
		if !c.Writer.Written() {
			c.Status(http.StatusNotFound)
		}
	}
}

const nativeFallbackKey = "modelspan_ark_native_fallback"
const submitModelKey = "modelspan_ark_submit_model"

// RouteVideoEndpoint uses the appropriate Seedance decoder for a native
// request. The distributor selects a channel by the unmodified public ID and
// the host then applies that channel's administrator-configured model mapping.
func RouteVideoEndpoint(fallback gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		name := c.GetString(submitModelKey)
		if !IsOfficialModel(name) {
			fallback(c)
			return
		}
		generation := jsplugin.DefaultRegistry.Generation()
		family := ModelFamily(name)
		for _, binding := range generation.LookupEndpointCandidates(c.Request.Method, c.Request.URL.Path, family) {
			if binding.Plugin.Meta.Key != pluginKey {
				continue
			}
			c.Set(jsplugin.ContextKeyPinnedEndpoint, jsplugin.PinnedEndpoint{
				Generation: generation, Plugin: binding.Plugin, Protocol: binding.Protocol, Operation: binding.Operation,
				Model: name, MappedModel: family, Candidates: []jsplugin.ProtocolBinding{binding},
			})
			c.Set(jsplugin.ContextKeyPinnedPlugin, jsplugin.PinnedPlugin{Generation: generation, Plugin: binding.Plugin})
			c.Next()
			return
		}
		c.AbortWithStatus(http.StatusServiceUnavailable)
	}
}

// CheckSelectedModel rechecks access after distribution, including channels
// pinned to a reference asset or draft created before the model was removed.
func CheckSelectedModel(c *gin.Context) {
	name := c.GetString(submitModelKey)
	if name == "" {
		c.Next()
		return
	}
	group := common.GetContextKeyString(c, constant.ContextKeyUsingGroup)
	groups := []string{group}
	if group == "auto" {
		groups = service.GetRequestAutoGroups(c, common.GetContextKeyString(c, constant.ContextKeyUserGroup))
	}
	channelID := common.GetContextKeyInt(c, constant.ContextKeyChannelId)
	if !model.IsChannelEnabledForAnyGroupModel(groups, name, channelID) {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	c.Next()
}

type responseCapture struct {
	gin.ResponseWriter
	header http.Header
	status int
	size   int
}

func capture(w gin.ResponseWriter) *responseCapture {
	return &responseCapture{ResponseWriter: w, header: make(http.Header), status: 200, size: -1}
}
func (w *responseCapture) Header() http.Header { return w.header }
func (w *responseCapture) Status() int         { return w.status }
func (w *responseCapture) Size() int           { return w.size }
func (w *responseCapture) Written() bool       { return w.size >= 0 }
func (w *responseCapture) WriteHeader(n int) {
	if !w.Written() {
		w.status = n
	}
}
func (w *responseCapture) WriteHeaderNow() {
	if w.size < 0 {
		w.size = 0
	}
}
func (w *responseCapture) Write(b []byte) (int, error) {
	w.WriteHeaderNow()
	w.size += len(b)
	return len(b), nil
}
func (w *responseCapture) WriteString(s string) (int, error) {
	w.WriteHeaderNow()
	w.size += len(s)
	return len(s), nil
}
func (w *responseCapture) Flush() { w.WriteHeaderNow() }

type reply struct {
	status int
	body   any
}

const replyKey = "modelspan_ark_reply"
const deliveredOrderKey = "modelspan_ark_delivered_order"

func respond(c *gin.Context, status int, body any) { c.Set(replyKey, reply{status, body}); c.Abort() }

func reject(c *gin.Context, status int, code, message string) {
	respond(c, status, gin.H{"error": gin.H{"code": code, "message": message}})
}

func publicError(status int) (string, string) {
	switch status {
	case 400, 413, 422:
		return "InvalidParameter", "The video request contains invalid or unsupported parameters."
	case 401:
		return "AuthenticationError", "A valid API key is required."
	case 402:
		return "InsufficientBalance", "The account has insufficient balance."
	case 403:
		return "AccessDenied", "This operation is unavailable for this API key."
	case 404:
		return "NotFound", "The requested task or model was not found."
	case 409:
		return "Conflict", "The request conflicts with the current task or asset state."
	case 429:
		return "TooManyRequests", "The rate limit was reached. Retry later."
	default:
		return "ServiceUnavailable", "Video generation is temporarily unavailable."
	}
}

// Suppress every internal response, including errors written by auth, channel
// selection or pricing middleware. Publish only our typed client result.
func Envelope() gin.HandlerFunc {
	return func(c *gin.Context) { withEnvelope(c, func(c *gin.Context) { c.Next() }) }
}

func withEnvelope(c *gin.Context, run gin.HandlerFunc) {
	writer := c.Writer
	w := capture(writer)
	c.Writer = w
	defer func() { c.Writer = writer }()
	run(c)
	c.Writer = writer
	if c.GetBool(nativeFallbackKey) {
		return // SelectRoute hands off with the original response writer.
	}
	for _, key := range []string{"Retry-After", "Idempotency-Key"} {
		if v := w.Header().Get(key); v != "" {
			c.Header(key, v)
		}
	}
	c.Header("Cache-Control", "no-store")
	if value, ok := c.Get(replyKey); ok {
		result := value.(reply)
		pending, trackDelivery := c.Get(deliveredOrderKey)
		if !trackDelivery {
			c.JSON(result.status, result.body)
			return
		}
		c.Status(result.status)
		if err := render.WriteJSON(writer, result.body); err != nil {
			return
		}
		// A disconnected SDK may replay its original POST without a key.
		// Keep the reservation until the successful reply has been written.
		if err := http.NewResponseController(writer).Flush(); err != nil || c.Request.Context().Err() != nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 5*time.Second)
		defer cancel()
		if err := model.DB.WithContext(ctx).Model(&order{}).
			Where("task_id = ? AND pending_hash IS NOT NULL", pending).Update("pending_hash", nil).Error; err != nil {
			common.SysError("ModelSpan video delivery could not release its pending reservation")
		}
		return
	}
	status := w.status
	if status < 400 {
		status = 500
	}
	code, msg := publicError(status)
	c.JSON(status, gin.H{"error": gin.H{"code": code, "message": msg}})
}

func Submit() gin.HandlerFunc {
	return func(c *gin.Context) { submitVideo(c, "") }
}

// OpenAICallback only claims the additional callback option for the metered
// Seedance models. All ordinary requests keep the original video flow.
func OpenAICallback() gin.HandlerFunc {
	return func(c *gin.Context) {
		if _, ok := jsplugin.DefaultRegistry.Get(pluginKey); !ok || !strings.HasPrefix(c.GetHeader("Content-Type"), "application/json") {
			c.Next()
			return
		}
		storage, err := common.GetBodyStorage(c)
		if err != nil {
			c.Next()
			return
		}
		c.Request.Body = io.NopCloser(common.NewReplayableBodyReader(storage))
		fields, err := common.ReadBodyJSONFields(storage, "callback_url", "model")
		if err != nil || !fields[0].Exists() || ModelFamily(fields[1].String()) == "" {
			c.Next()
			return
		}
		withEnvelope(c, func(c *gin.Context) { submitVideo(c, "openai_video") })
	}
}

// RenderVideoRejection exposes the metered Seedance decoder's parameter
// message without including internal candidate names in the public protocol.
func RenderVideoRejection(c *gin.Context, name string, rejected map[string][]string) bool {
	if ModelFamily(name) == "" {
		return false
	}
	for detail, plugins := range rejected {
		if slices.Contains(plugins, pluginKey) {
			if id := c.GetString(common.RequestIdKey); id != "" {
				detail = common.MessageWithRequestId(detail, id)
			}
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": gin.H{
				"type": "invalid_request_error", "code": "invalid_parameter", "message": detail,
			}})
			return true
		}
	}
	return false
}

func submitVideo(c *gin.Context, format string) {
	owner := c.GetInt("id")
	if owner <= 0 {
		reject(c, 401, "AuthenticationError", "A valid API key is required.")
		return
	}
	db := model.DB.WithContext(c.Request.Context())
	var body map[string]json.RawMessage
	if err := common.UnmarshalBodyReusable(c, &body); err != nil || body == nil {
		reject(c, 400, "InvalidParameter", "Send one JSON video request.")
		return
	}
	if format == "" {
		// The official Python SDK serializes every unset option as null.
		// Apply the same defaults and reservation hash as an omitted option.
		for _, field := range []string{
			"callback_url", "safety_identifier", "return_last_frame", "service_tier", "execution_expires_after", "priority",
			"generate_audio", "draft", "camera_fixed", "watermark", "seed", "resolution", "ratio", "duration",
			"frames", "tools", "output_format", "omni_reference_task_type",
		} {
			if string(body[field]) == "null" {
				delete(body, field)
			}
		}
	}
	var name, callback string
	_ = common.Unmarshal(body["model"], &name)
	family := ModelFamily(name)
	if family == "" {
		reject(c, 400, "InvalidModel", "The selected model is unavailable.")
		return
	}
	if format == "" {
		handoff, err := UseNativeFallback(c, name)
		if err != nil {
			reject(c, http.StatusServiceUnavailable, "ServiceUnavailable", "The video model is temporarily unavailable.")
			return
		}
		if handoff {
			c.Set(nativeFallbackKey, true)
			c.Abort()
			return
		}
	}
	if !tokenAllows(c, name) {
		reject(c, 403, "AccessDenied", "This model is unavailable for this API key.")
		return
	}
	if raw, exists := body["callback_url"]; exists {
		if string(raw) == "null" || common.Unmarshal(raw, &callback) != nil || callback == "" || validateCallbackURL(callback) != nil {
			reject(c, 400, "InvalidParameter", "Use a public HTTPS callback_url.")
			return
		}
	}
	// The official API supports sample creation on the 2.5 standard model.
	if family != "seedance-2-5" && string(body["draft"]) == "true" {
		reject(c, 400, "InvalidParameter", "Draft generation requires Seedance 2.5 Standard.")
		return
	}
	key := c.GetHeader("Idempotency-Key")
	if !validKey(key) {
		reject(c, 400, "InvalidParameter", "Use an Idempotency-Key of up to 128 printable characters.")
		return
	}
	canonical, err := common.Marshal(body)
	if err != nil {
		reject(c, 400, "InvalidParameter", "Invalid JSON request.")
		return
	}
	delete(body, "callback_url")
	if format == "" {
		if err := resolveDraft(db, owner, body); err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				reject(c, 404, "NotFound", "The requested draft was not found.")
			} else if errors.Is(err, errDraftResolution) {
				reject(c, 400, "InvalidParameter", "When using draft_task, set resolution to 1080p or 4k.")
			} else if errors.Is(err, errInvalidContent) {
				reject(c, 400, "InvalidParameter", "Supply a content array with a valid draft task ID.")
			} else {
				reject(c, 500, "ServiceUnavailable", "The draft could not be retrieved.")
			}
			return
		}
	}
	o, fresh, err := reserveOrder(db, order{OwnerID: owner, PayloadHash: digest(string(canonical)), CallbackURL: callback, CallbackFormat: format}, key)
	if errors.Is(err, errKeyConflict) {
		reject(c, 409, "IdempotencyConflict", "This Idempotency-Key was used for a different request.")
		return
	}
	if err != nil {
		reject(c, 500, "ServiceUnavailable", "Could not reserve this video request.")
		return
	}
	if key == "" && format == "openai_video" {
		key = o.AutoKey
	}
	if key != "" {
		c.Header("Idempotency-Key", key)
	}
	if fresh {
		inner, err := common.Marshal(body)
		if err != nil {
			reject(c, 400, "InvalidParameter", "Invalid JSON request.")
			return
		}
		storage, err := common.CreateBodyStorage(inner)
		if err != nil {
			reject(c, 500, "ServiceUnavailable", "Could not prepare this request.")
			return
		}
		common.CleanupBodyStorage(c)
		c.Set(common.KeyBodyStorage, storage)
		orig := c.Request
		// Let the normal billing/insert transaction finish if the client
		// disconnects during submission. The caller can replay its key.
		submitCtx, cancel := context.WithTimeout(context.WithoutCancel(orig.Context()), 2*time.Minute)
		working := orig.Clone(submitCtx)
		working.URL.Path = "/v1/videos"
		working.URL.RawPath = ""
		working.Body = io.NopCloser(common.NewReplayableBodyReader(storage))
		working.ContentLength = int64(len(inner))
		c.Request = working
		common.SetContextKey(c, constant.ContextKeyReservedTaskID, o.TaskID)
		c.Set(submitModelKey, name)
		service.GetChannelConstraints(c).AddFilter(dto.ChannelFilter{Kind: dto.FilterTaskPluginIdentity, TaskPluginKey: pluginKey})
		writer := c.Writer
		response := capture(writer)
		c.Writer = response
		func() {
			defer func() {
				c.Writer = writer
				c.Request = orig
				cancel()
			}()
			c.Next()
		}()
		if response.status >= 400 {
			// A host may have saved the task before a settlement or response
			// error. In that case continue observing the very same order.
			saveCtx, stop := context.WithTimeout(context.WithoutCancel(orig.Context()), 5*time.Second)
			detached := model.DB.WithContext(saveCtx)
			_, lookupErr := syncOrder(detached, &o)
			if errors.Is(lookupErr, gorm.ErrRecordNotFound) {
				changes := map[string]any{"failure_status": response.status, "callback_next_at": -1}
				if response.status < 500 && response.status != http.StatusRequestTimeout {
					changes["pending_hash"] = nil
				}
				if err := detached.Model(&o).Updates(changes).Error; err == nil {
					o.FailureStatus = response.status
				}
			}
			stop()
		}
	}
	awaitOfficial(c, &o)
}

var errInvalidContent = errors.New("invalid content")
var errDraftResolution = errors.New("invalid draft final resolution")

func resolveDraft(db *gorm.DB, owner int, body map[string]json.RawMessage) error {
	var content []map[string]json.RawMessage
	if err := common.Unmarshal(body["content"], &content); err != nil || len(content) == 0 {
		return errInvalidContent
	}
	for _, item := range content {
		var kind string
		_ = common.Unmarshal(item["type"], &kind)
		if kind != "draft_task" {
			continue
		}
		var draft map[string]string
		if len(content) != 1 || len(item) != 2 || common.Unmarshal(item["draft_task"], &draft) != nil || len(draft) != 1 || !officialTaskID.MatchString(draft["id"]) {
			return errInvalidContent
		}
		localID, err := LocalTaskID(db, owner, draft["id"])
		if err != nil {
			return err
		}
		var resolution string
		if common.Unmarshal(body["resolution"], &resolution) != nil || (resolution != "1080p" && resolution != "4k") {
			return errDraftResolution
		}
		item["draft_task"], _ = common.Marshal(map[string]string{"id": localID})
		body["content"], _ = common.Marshal(content)
	}
	return nil
}

func awaitOfficial(c *gin.Context, o *order) {
	awaitOfficialWithLookup(c, o, 5*time.Second, lookupOfficialID)
}

// Concurrent retries on one gateway share the lookup interval for this order.
// The conditional binding in the ledger also protects retries across gateways.
var officialLookupAfter sync.Map

func claimOfficialLookup(taskID string, interval time.Duration) (bool, time.Time) {
	for {
		now := time.Now()
		next := now.Add(interval)
		if previous, loaded := officialLookupAfter.LoadOrStore(taskID, next); loaded {
			if until := previous.(time.Time); until.After(now) {
				return false, until
			}
			if !officialLookupAfter.CompareAndSwap(taskID, previous, next) {
				continue
			}
		}
		time.AfterFunc(time.Until(next), func() { officialLookupAfter.CompareAndDelete(taskID, next) })
		return true, next
	}
}

func awaitOfficialWithLookup(c *gin.Context, o *order, interval time.Duration, lookup func(context.Context, *model.Task) string) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Minute)
	defer cancel()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	probeTimer := time.NewTimer(interval)
	defer probeTimer.Stop()
	var nextProbe time.Time
	var probeDue <-chan time.Time
	db := model.DB.WithContext(ctx)
	for {
		if ctx.Err() != nil {
			break
		}
		if o.FailureStatus > 0 {
			code, msg := publicError(o.FailureStatus)
			reject(c, o.FailureStatus, code, msg)
			return
		}
		task, err := syncOrder(db, o)
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			if ctx.Err() != nil {
				break
			}
			reject(c, 503, "ServiceUnavailable", "The video task is temporarily unavailable.")
			return
		}
		if errors.Is(err, gorm.ErrRecordNotFound) && time.Since(o.CreatedAt) > 4*time.Minute {
			reject(c, 503, "ServiceUnavailable", "The video task is temporarily unavailable.")
			return
		}
		openAIReady := o.CallbackFormat == "openai_video" && task != nil
		if openAIReady || o.OfficialID != nil {
			if o.PendingHash != nil {
				c.Set(deliveredOrderKey, o.TaskID)
			}
			if openAIReady {
				respond(c, 200, task.ToOpenAIVideo())
			} else {
				respond(c, 200, gin.H{"id": *o.OfficialID})
			}
			return
		}
		if task != nil && task.Status == model.TaskStatusFailure {
			if err := db.Model(o).Updates(map[string]any{"failure_status": 422, "pending_hash": nil, "callback_next_at": -1}).Error; err != nil {
				reject(c, 503, "ServiceUnavailable", "The video task is temporarily unavailable.")
				return
			}
			reject(c, 422, "GenerationFailed", "The task failed before Ark assigned a task ID.")
			return
		}
		if task != nil && task.Status == model.TaskStatusSuccess {
			reject(c, 502, "ServiceUnavailable", "The video task receipt is incomplete.")
			return
		}
		if task != nil && !time.Now().Before(nextProbe) {
			var claimed bool
			claimed, nextProbe = claimOfficialLookup(o.TaskID, interval)
			probeTimer.Reset(time.Until(nextProbe))
			probeDue = probeTimer.C
			if claimed {
				// The shared worker alone updates task state, callbacks and billing.
				if id := lookup(ctx, task); officialTaskID.MatchString(id) {
					if err := bindOfficialID(db, o, id); err != nil {
						if ctx.Err() != nil {
							break
						}
						reject(c, 503, "ServiceUnavailable", "The video task is temporarily unavailable.")
						return
					}
					continue
				}
			}
		}
		select {
		case <-ctx.Done():
			continue
		case <-tick.C:
		case <-probeDue:
		}
		// A concurrent caller or the background worker may have obtained the ID.
		if err := db.Where("task_id = ? AND owner_id = ?", o.TaskID, o.OwnerID).Take(o).Error; err != nil && ctx.Err() == nil {
			reject(c, 503, "ServiceUnavailable", "The video task is temporarily unavailable.")
			return
		}
	}
	c.Header("Retry-After", "3")
	reject(c, 503, "ServiceUnavailable", "The video task is temporarily unavailable.")
}

func Query(c *gin.Context) {
	o, task, ok := customerTask(c)
	if !ok {
		return
	}
	out, err := orderSnapshot(task, o)
	if err != nil {
		reject(c, 502, "InvalidTaskResult", "The official task result is incomplete.")
		return
	}
	respond(c, 200, out)
}

func tokenAllows(c *gin.Context, name string) bool {
	if !common.GetContextKeyBool(c, constant.ContextKeyTokenModelLimitEnabled) {
		return true
	}
	limits, _ := common.GetContextKeyType[map[string]bool](c, constant.ContextKeyTokenModelLimit)
	return middleware.TokenModelLimitAllows(limits, name)
}
