package arkvideo

import (
	"errors"
	"net/url"
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	videojs "github.com/QuantumNous/new-api/relay/channel/task/jsplugin"
)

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
		Content     struct {
			Video string `json:"video_url"`
			Frame string `json:"last_frame_url"`
		} `json:"content"`
		Usage *struct {
			Total      *int64 `json:"total_tokens"`
			Completion *int64 `json:"completion_tokens"`
		} `json:"usage"`
	}
	if len(task.Data) > 0 {
		if err := common.Unmarshal(task.Data, &data); err != nil {
			return nil, err
		}
	}
	status := "queued"
	switch task.Status {
	case model.TaskStatusSuccess:
		status = "succeeded"
	case model.TaskStatusInProgress:
		status = "running"
	case model.TaskStatusFailure:
		status = "failed"
		if data.Status == "expired" || data.Status == "cancelled" {
			status = data.Status
		}
	}
	name := officialModel(task.Properties.OriginModelName)
	if name == "" {
		name = officialModel(data.Model)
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
	if slices.Contains([]string{"adaptive", "16:9", "9:16", "4:3", "3:4", "1:1", "21:9"}, data.Ratio) {
		out["ratio"] = data.Ratio
	}
	data.Resolution = strings.ToLower(data.Resolution)
	if slices.Contains([]string{"480p", "720p", "1080p", "4k"}, data.Resolution) {
		out["resolution"] = data.Resolution
	}
	if status == "failed" || status == "expired" {
		out["error"] = map[string]string{"code": "GenerationFailed", "message": "Video generation did not complete."}
	}
	if status != "succeeded" {
		return out, nil
	}
	if !officialMedia(data.Content.Video) || data.Usage == nil || data.Usage.Total == nil || *data.Usage.Total < 1 || data.Usage.Completion == nil || *data.Usage.Completion < 0 || out["resolution"] == nil || data.Duration == nil || *data.Duration < 1 {
		return nil, errors.New("official video receipt is incomplete")
	}
	out["usage"] = map[string]int64{"total_tokens": *data.Usage.Total, "completion_tokens": *data.Usage.Completion}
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
