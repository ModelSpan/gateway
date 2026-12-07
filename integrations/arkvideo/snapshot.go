package arkvideo

import (
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	videojs "github.com/QuantumNous/new-api/relay/channel/task/jsplugin"
)

var outputRatio = regexp.MustCompile(`^[1-9][0-9]{0,4}:[1-9][0-9]{0,4}$`)

// TaskModel uses the immutable customer model. Earlier native orders stored
// the family alone; recover their exact version only from the order itself.
func TaskModel(task *model.Task) string {
	origin := task.Properties.OriginModelName
	if IsOfficialModel(origin) {
		return origin
	}
	family := ModelFamily(origin)
	if family == "" {
		return ""
	}
	var receipt struct {
		Model string `json:"model"`
	}
	_ = common.Unmarshal(task.Data, &receipt)
	for _, candidate := range []string{task.Properties.UpstreamModelName, receipt.Model} {
		if IsOfficialModel(candidate) && ModelFamily(candidate) == family {
			return candidate
		}
	}
	return origin
}

// Only typed Ark fields may leave this package. The stored receipt can also
// contain intermediary identifiers, transport errors and wholesale prices.
func officialSnapshot(task *model.Task, id string) (map[string]any, error) {
	if !officialTaskID.MatchString(id) {
		return nil, errors.New("official task identifier is unavailable")
	}
	var data struct {
		DraftTaskID string `json:"draft_task_id"`
		Status      string `json:"status"`
		Model       string `json:"model"`
		Created     int64  `json:"created_at"`
		Updated     int64  `json:"updated_at"`
		Duration    *int   `json:"duration"`
		Seed        *int64 `json:"seed"`
		Resolution  string `json:"resolution"`
		Ratio       string `json:"ratio"`
		Audio       *bool  `json:"generate_audio"`
		Draft       *bool  `json:"draft"`
		FPS         *int   `json:"framespersecond"`
		Expires     *int   `json:"execution_expires_after"`
		Priority    *int   `json:"priority"`
		Format      string `json:"output_format"`
		Tier        string `json:"service_tier"`
		SafetyID    string `json:"safety_identifier"`
		Tools       []struct {
			Type string `json:"type"`
		} `json:"tools"`
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
		Content struct {
			Video string `json:"video_url"`
			Frame string `json:"last_frame_url"`
		} `json:"content"`
		Usage *struct {
			Total      *int64 `json:"total_tokens"`
			Completion *int64 `json:"completion_tokens"`
			ToolUsage  *struct {
				WebSearch *int64 `json:"web_search"`
			} `json:"tool_usage"`
		} `json:"usage"`
	}
	if len(task.Data) > 0 {
		if err := common.Unmarshal(task.Data, &data); err != nil {
			return nil, err
		}
	}
	status := taskStatus(task.Status, data.Status, false)
	name := TaskModel(task)
	expected := task.Properties.OriginModelName
	target := task.Properties.UpstreamModelName
	if !compatibleModelTarget(expected, target) {
		return nil, errors.New("selected video model does not match the requested model")
	}
	if IsOfficialModel(target) {
		expected = target
	}
	if !compatibleModelTarget(expected, data.Model) || IsOfficialModel(data.Model) && IsOfficialModel(expected) && expected != data.Model {
		return nil, errors.New("official video receipt model does not match the selected model")
	}
	if name == "" {
		return nil, errors.New("official video model is unavailable")
	}
	out := map[string]any{"id": id, "model": name, "status": status}
	created, updated := data.Created, data.Updated
	if created == 0 {
		created = task.SubmitTime
	}
	if updated == 0 {
		updated = task.UpdatedAt
	}
	out["created_at"], out["updated_at"] = created, updated
	if data.Duration != nil {
		out["duration"] = *data.Duration
	}
	if officialTaskID.MatchString(data.DraftTaskID) {
		out["draft_task_id"] = data.DraftTaskID
	}
	if data.Seed != nil {
		out["seed"] = *data.Seed
	}
	if data.Audio != nil {
		out["generate_audio"] = *data.Audio
	}
	if data.Draft != nil {
		out["draft"] = *data.Draft
	}
	if data.FPS != nil {
		out["framespersecond"] = *data.FPS
	}
	if data.Expires != nil && *data.Expires >= 3600 && *data.Expires <= 259200 {
		out["execution_expires_after"] = *data.Expires
	}
	if data.Priority != nil && *data.Priority >= 0 && *data.Priority <= 9 {
		out["priority"] = *data.Priority
	}
	if data.Format == "mp4" || data.Format == "mov" {
		out["output_format"] = data.Format
	}
	if data.Tier == "default" || data.Tier == "flex" {
		out["service_tier"] = data.Tier
	}
	if len(data.Tools) == 1 && data.Tools[0].Type == "web_search" {
		out["tools"] = []map[string]string{{"type": "web_search"}}
	}
	if data.SafetyID != "" {
		var requested struct {
			SafetyID string `json:"safety_identifier"`
		}
		if common.Unmarshal(task.PrivateData.PluginState, &requested) == nil && requested.SafetyID == data.SafetyID {
			out["safety_identifier"] = data.SafetyID
		}
	}
	if data.Ratio == "adaptive" || outputRatio.MatchString(data.Ratio) {
		out["ratio"] = data.Ratio
	}
	data.Resolution = strings.ToLower(data.Resolution)
	if slices.Contains([]string{"480p", "720p", "1080p", "4k"}, data.Resolution) {
		out["resolution"] = data.Resolution
	}
	if status == "failed" || status == "expired" {
		code := "GenerationFailed"
		switch data.Error.Code {
		case "InvalidParameter", "InvalidParameter.TaskTypeConstraint", "InvalidParameter.TaskTypeMismatch",
			"InputTextSensitiveContentDetected", "InputImageSensitiveContentDetected",
			"InputImageSensitiveContentDetected.PolicyViolation", "InputImageSensitiveContentDetected.PrivacyInformation",
			"OutputVideoSensitiveContentDetected", "InternalServiceError":
			code = data.Error.Code
		}
		out["error"] = map[string]string{"code": code, "message": "Video generation did not complete."}
	}
	if status != "succeeded" {
		return out, nil
	}
	if !officialMedia(data.Content.Video) || data.Usage == nil || data.Usage.Total == nil || *data.Usage.Total < 1 || data.Usage.Completion == nil || *data.Usage.Completion < 0 || out["resolution"] == nil || data.Duration == nil || *data.Duration < 1 {
		return nil, errors.New("official video receipt is incomplete")
	}
	usage := map[string]any{"total_tokens": *data.Usage.Total, "completion_tokens": *data.Usage.Completion}
	if tools := data.Usage.ToolUsage; tools != nil && tools.WebSearch != nil && *tools.WebSearch >= 0 {
		usage["tool_usage"] = map[string]int64{"web_search": *tools.WebSearch}
	}
	out["usage"] = usage
	content := map[string]string{"video_url": data.Content.Video}
	if officialMedia(data.Content.Frame) {
		content["last_frame_url"] = data.Content.Frame
	}
	out["content"] = content
	return out, nil
}

func officialMedia(raw string) bool {
	u, err := url.ParseRequestURI(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || len(u.Path) < 2 {
		return false
	}
	switch u.Host {
	case "ark-acg-cn-beijing.tos-cn-beijing.volces.com", "ark-content-generation-cn-beijing.tos-cn-beijing.volces.com", "ark-content-generation-v2-cn-beijing.tos-cn-beijing.volces.com":
		return true
	}
	return false
}

// Use the same converter as the public GET /v1/videos/:id, so every status,
// error envelope and the signed video URL match the pollable video snapshot.
func openAISnapshot(task *model.Task) (map[string]any, error) {
	plugin, ok := jsplugin.DefaultRegistry.Get(pluginKey)
	if !ok {
		return nil, errors.New("video protocol is unavailable")
	}
	data, err := videojs.New(plugin).ConvertToOpenAIVideo(task)
	if err != nil {
		return nil, err
	}
	var result map[string]any
	if err := common.Unmarshal(data, &result); err != nil {
		return nil, err
	}
	return result, nil
}
