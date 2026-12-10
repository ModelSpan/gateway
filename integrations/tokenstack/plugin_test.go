package tokenstack_test

import (
	"crypto/sha256"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pluginkit"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSeedanceProtocol(t *testing.T) {
	source, err := os.ReadFile("plugin.js")
	require.NoError(t, err)
	plugin, err := pluginkit.CompilePlugin(string(source), pluginkit.Options{})
	require.NoError(t, err)
	type object = map[string]any
	model := "seedance-2-5"
	alias := "doubao-seedance-2-5-260628"
	origin := "https://ark.cn-beijing.volces.com"
	contextFor := func(request object) object {
		return object{"model": model, "baseUrl": origin, "apiKey": "example", "requestBody": request}
	}
	call := func(hook string, args ...any) (object, error) {
		t.Helper()
		v, err := plugin.Engine.Call(t.Context(), hook, args...)
		if err != nil {
			return nil, err
		}
		return v.(map[string]any), nil
	}
	text := []any{object{"type": "text", "text": "A bird"}}
	t.Run("provider endpoint and native parameters including false and zero", func(t *testing.T) {
		ctx := contextFor(object{
			"content": text, "duration": 4, "resolution": "480p", "ratio": "9:16",
			"seed": 0, "generate_audio": false, "watermark": true,
		})
		ctx["baseUrl"] = "https://example.invalid"
		ctx["upstreamModel"] = alias
		v, err := call("buildSubmitRequest", ctx)
		require.NoError(t, err)
		assert.Equal(t, "https://example.invalid/api/v1/private/sd2/generations/tasks", v["url"])
		assert.JSONEq(t, `{"model":"doubao-seedance-2-5-260628","content":[{"type":"text","text":"A bird"}],
			"duration":4,"resolution":"480p","ratio":"9:16","seed":0,"generate_audio":false,"watermark":true}`,
			jsonText(t, v["body"]))
	})
	t.Run("direct Ark endpoint and receipt preserve official id", func(t *testing.T) {
		ctx := contextFor(object{"content": text})
		ctx["upstreamModel"] = "ep-20261207120000-abcde"
		v, err := call("buildSubmitRequest", ctx)
		require.NoError(t, err)
		assert.Equal(t, origin+"/api/v3/contents/generations/tasks", v["url"])
		assert.Equal(t, ctx["upstreamModel"], v["body"].(object)["model"])
		id := "cgt-20261207120000-abcde"
		v, err = call("parseSubmitResponse", ctx, object{"body": object{"id": id}})
		require.NoError(t, err)
		assert.Equal(t, object{"volc_task_id": id}, v["taskData"])
		ctx["taskId"] = id
		v, err = call("buildQueryRequest", ctx)
		require.NoError(t, err)
		assert.Equal(t, origin+"/api/v3/contents/generations/tasks/"+id, v["url"])
		ctx["baseUrl"] = "https://ark.cn-beijing.volces.com.example.org"
		v, err = call("buildSubmitRequest", ctx)
		require.NoError(t, err)
		assert.Equal(t, "https://ark.cn-beijing.volces.com.example.org/api/v1/private/sd2/generations/tasks", v["url"])
		assert.Equal(t, ctx["upstreamModel"], v["body"].(object)["model"])
	})
	t.Run("channel mapping controls the submitted ID and family limits", func(t *testing.T) {
		const version = "doubao-seedance-2-5-270101"
		schema, _ := plugin.Meta.UsageForModels("provider-deployment-v2", version)
		assert.Contains(t, schema["resolution"].Enum, "4k")
		schema, _ = plugin.Meta.UsageForModels("seedance-2-0", "client-video")
		assert.NotContains(t, schema["resolution"].Enum, "4k")
		for _, tc := range []struct{ public, mapped, sent string }{
			{version, "", version},
			{model, version, version},
			{version, model, model},
			{version, "provider-deployment-v2", "provider-deployment-v2"},
			{"client-video", model, model},
		} {
			ctx := contextFor(object{"content": text, "resolution": "4k", "duration": 4})
			ctx["model"], ctx["upstreamModel"] = tc.public, tc.mapped
			v, err := call("buildSubmitRequest", ctx)
			require.NoError(t, err, "%v", tc)
			assert.Equal(t, tc.sent, v["body"].(object)["model"])
			facts, err := call("extractUsage", ctx)
			require.NoError(t, err)
			assert.JSONEq(t, `{"tokens":785700,"resolution":"4k","video_input":false}`, jsonText(t, facts))
		}
		ctx := contextFor(object{"content": text, "resolution": "4k", "duration": 4})
		ctx["upstreamModel"] = "doubao-seedance-2-0-270101"
		_, err := call("buildSubmitRequest", ctx)
		require.ErrorContains(t, err, "Use 480p, 720p or 1080p")
		ctx["upstreamModel"] = "doubao-seedance-2-5-mini-270101"
		_, err = call("extractUsage", ctx)
		require.ErrorContains(t, err, "Unsupported video model")
	})
	for _, tc := range []struct {
		short, version        string
		maxSeconds, pixels480 int
		maxImages, maxAudio   int
	}{
		{"seedance-2-0-fast", "260128", 15, 864 * 496, 9, 3},
		{"seedance-2-0-mini", "260615", 15, 864 * 496, 9, 3},
		{"seedance-2-5-flash", "261115", 30, 854 * 480, 10, 5},
	} {
		t.Run(tc.short, func(t *testing.T) {
			listed := "doubao-" + tc.short + "-" + tc.version
			shortSchema, examples := plugin.Meta.UsageForModel(tc.short)
			for _, publicID := range []string{tc.short, listed} {
				require.Contains(t, plugin.Meta.Models, publicID)
				schema, samples := plugin.Meta.UsageForModel(publicID)
				assert.Equal(t, shortSchema, schema)
				assert.Equal(t, examples, samples)
				assert.ElementsMatch(t, []string{"480p", "720p"}, schema["resolution"].Enum)
				assert.Equal(t, "token", schema["tokens"].Unit)
			}
			official := "doubao-" + tc.short + "-270101"
			ctx := contextFor(object{"content": text, "duration": 4, "resolution": "480p"})
			ctx["model"], ctx["upstreamModel"] = tc.short, official
			schema, _ := plugin.Meta.UsageForModels(official, tc.short)
			assert.ElementsMatch(t, []string{"480p", "720p"}, schema["resolution"].Enum)
			v, err := call("buildSubmitRequest", ctx)
			require.NoError(t, err)
			assert.Equal(t, official, v["body"].(object)["model"])
			v, err = call("extractUsage", ctx)
			require.NoError(t, err)
			expected := object{"tokens": (tc.pixels480*97 + 1023) / 1024, "resolution": "480p", "video_input": false}
			assert.JSONEq(t, jsonText(t, expected), jsonText(t, v))

			ctx["model"], ctx["upstreamModel"] = official, "deployment-video"
			ctx["requestBody"] = object{"prompt": "A bird", "seconds": tc.maxSeconds, "resolution": "720p"}
			v, err = call("buildSubmitRequest", ctx)
			require.NoError(t, err)
			assert.Equal(t, "deployment-video", v["body"].(object)["model"])
			assert.JSONEq(t, jsonText(t, tc.maxSeconds), jsonText(t, v["body"].(object)["duration"]))
			for _, invalid := range []object{
				{"content": text, "resolution": "1080p"}, {"content": text, "resolution": "4k"},
				{"content": text, "duration": 3}, {"content": text, "duration": tc.maxSeconds + 1},
				{"content": text, "draft": true}, {"content": []any{object{"type": "draft_task", "draft_task": object{"id": "task_local"}}}},
			} {
				ctx["requestBody"] = invalid
				_, err := call("extractUsage", ctx)
				require.Error(t, err, "%v", invalid)
			}
			ctx["requestBody"] = object{"content": text, "duration": -1}
			v, err = call("extractUsage", ctx)
			require.NoError(t, err)
			expected = object{"tokens": 900 * (24*tc.maxSeconds + 1), "resolution": "720p", "video_input": false}
			assert.JSONEq(t, jsonText(t, expected), jsonText(t, v))

			image := object{"type": "image_url", "role": "reference_image", "image_url": object{"url": "https://example.org/image"}}
			audio := object{"type": "audio_url", "role": "reference_audio", "audio_url": object{"url": "https://example.org/audio"}}
			var refs []any
			for range tc.maxImages {
				refs = append(refs, image)
			}
			for range tc.maxAudio {
				refs = append(refs, audio)
			}
			ctx["requestBody"] = object{"content": refs}
			_, err = call("extractUsage", ctx)
			require.NoError(t, err)
			for _, extra := range []object{image, audio} {
				ctx["requestBody"] = object{"content": append(refs, extra)}
				_, err = call("extractUsage", ctx)
				require.ErrorContains(t, err, "Too many reference media items")
			}
			ctx["requestBody"] = object{"content": []any{audio}, "output_format": "mov"}
			_, err = call("extractUsage", ctx)
			if tc.short == "seedance-2-5-flash" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "Include a reference image")
			}
		})
	}
	t.Run("versioned Ark model IDs and optional fields survive the relay", func(t *testing.T) {
		ctx := contextFor(object{"content": text, "resolution": "4k", "duration": 4, "return_last_frame": false,
			"output_format": "mov", "execution_expires_after": 3600, "priority": 0, "safety_identifier": "client-a",
			"service_tier": "default", "tools": []any{object{"type": "web_search"}}})
		ctx["baseUrl"] = "https://example.invalid"
		ctx["model"] = "doubao-seedance-2-5-260628"
		v, err := call("buildSubmitRequest", ctx)
		require.NoError(t, err)
		body := v["body"].(object)
		assert.Equal(t, ctx["model"], body["model"])
		for k, expected := range ctx["requestBody"].(object) {
			assert.JSONEq(t, jsonText(t, expected), jsonText(t, body[k]), k)
		}
		v, err = call("extractUsage", ctx)
		require.NoError(t, err)
		assert.JSONEq(t, `{"resolution":"4k","tokens":785700,"video_input":false}`, jsonText(t, v))
		v, err = call("parseSubmitResponse", ctx, object{"body": object{"id": "provider-job"}})
		require.NoError(t, err)
		assert.Equal(t, object{"safety_identifier": "client-a"}, v["state"])
		ctx["model"] = "doubao-seedance-2-0-260128"
		ctx["requestBody"] = object{"content": text, "duration": -1, "return_last_frame": true}
		v, err = call("buildSubmitRequest", ctx)
		require.NoError(t, err)
		assert.JSONEq(t, `{"model":"doubao-seedance-2-0-260128","content":[{"type":"text","text":"A bird"}],
			"resolution":"720p","duration":-1,"return_last_frame":true}`, jsonText(t, v["body"]))
	})
	t.Run("draft creation and owner-resolved final", func(t *testing.T) {
		v, err := call("buildSubmitRequest", contextFor(object{"content": text, "draft": true, "duration": 4}))
		require.NoError(t, err)
		assert.Equal(t, "480p", v["body"].(object)["resolution"])
		localID := "task_local"
		realID := "cgt-20261203120000-abcde"
		body := object{"content": []any{object{"type": "draft_task", "draft_task": object{"id": localID}}},
			"resolution": "1080p", "watermark": false, "output_format": "mov", "return_last_frame": true, "execution_expires_after": 3600,
			"service_tier": "default", "priority": 0, "safety_identifier": "client-b"}
		intent, err := plugin.Engine.CallPath(t.Context(), "protocols", []string{"openai_video", "decodeRequest"},
			object{"model": model, "body": object{"kind": "json", "value": body}})
		require.NoError(t, err)
		assert.Equal(t, []any{localID}, intent.(object)["originTaskIds"])
		ctx := contextFor(body)
		ctx["upstreamModel"] = alias
		_, err = call("buildSubmitRequest", ctx)
		require.ErrorContains(t, err, "successful draft")
		ctx["originTasks"] = []any{object{"taskId": localID, "upstreamTaskId": "provider-id",
			"action": "draft", "status": "SUCCESS", "data": object{"model": alias, "volc_task_id": realID}}}
		v, err = call("buildSubmitRequest", ctx)
		require.NoError(t, err)
		assert.JSONEq(t, `{"model":"doubao-seedance-2-5-260628","content":[
			{"type":"draft_task","draft_task":{"id":"cgt-20261203120000-abcde"}}],"resolution":"1080p","watermark":false,
			"output_format":"mov","return_last_frame":true,"execution_expires_after":3600,"service_tier":"default","priority":0,"safety_identifier":"client-b"}`,
			jsonText(t, v["body"]))
		v, err = call("extractUsage", ctx)
		require.NoError(t, err)
		assert.JSONEq(t, `{"resolution":"1080p","tokens":1460025,"video_input":false}`, jsonText(t, v))
		ctx["originTasks"].([]any)[0].(object)["data"].(object)["duration"] = 4
		v, err = call("extractUsage", ctx)
		require.NoError(t, err)
		assert.JSONEq(t, `{"resolution":"1080p","tokens":196425,"video_input":false}`, jsonText(t, v))

		delete(body, "resolution")
		v, err = call("buildSubmitRequest", ctx)
		require.NoError(t, err)
		assert.Equal(t, "1080p", v["body"].(object)["resolution"])
		v, err = call("parseSubmitResponse", ctx, object{"body": object{"id": realID}})
		require.NoError(t, err)
		assert.Equal(t, "1080p", v["state"].(object)["final_resolution"])

		body["resolution"], body["draft"] = "4k", false
		v, err = call("buildSubmitRequest", ctx)
		require.NoError(t, err)
		assert.Equal(t, false, v["body"].(object)["draft"])
		ctx["baseUrl"] = "https://corp.tokenstack.cc/"
		v, err = call("buildSubmitRequest", ctx)
		require.NoError(t, err)
		assert.NotContains(t, v["body"], "draft")
		assert.Equal(t, "4k", v["body"].(object)["resolution"])
		v, err = call("extractUsage", ctx)
		require.NoError(t, err)
		assert.JSONEq(t, `{"resolution":"4k","tokens":785700,"video_input":false}`, jsonText(t, v))
		submit, err := call("parseSubmitResponse", ctx, object{"body": object{"id": realID}})
		require.NoError(t, err)
		assert.Equal(t, object{"safety_identifier": "client-b", "final_resolution": "4k"}, submit["state"])
		query := object{"state": submit["state"]}
		result := object{"status": "succeeded", "resolution": "4k", "usage": object{"total_tokens": 781344}}
		v, err = call("parseTaskResult", query, result)
		require.NoError(t, err)
		assert.Equal(t, "SUCCESS", v["status"])
		v, err = call("extractUsageOnComplete", query, v, result)
		require.NoError(t, err)
		assert.JSONEq(t, `{"tokens":781344}`, jsonText(t, v))
		for _, actual := range []any{"1080p", nil} {
			result["resolution"] = actual
			v, err = call("parseTaskResult", query, result)
			require.NoError(t, err)
			assert.Equal(t, "FAILURE", v["status"])
			v, err = call("extractUsageOnComplete", query, v, result)
			require.NoError(t, err)
			assert.Empty(t, v)
		}
		for _, invalid := range []object{
			{"resolution": "480p"}, {"resolution": "720p"}, {"resolution": "4k", "draft": true},
			{"resolution": "4k", "duration": 4}, {"resolution": "4k", "ratio": "16:9"},
			{"resolution": "4k", "seed": 0}, {"resolution": "4k", "generate_audio": false},
			{"resolution": "4k", "omni_reference_task_type": "auto"}, {"resolution": "4k", "tools": []any{}},
		} {
			invalid["content"] = body["content"]
			_, err := call("extractUsage", contextFor(invalid))
			require.Error(t, err, "%v", invalid)
		}
		ctx["upstreamModel"] = "doubao-seedance-2-5-270101"
		_, err = call("buildSubmitRequest", ctx)
		require.ErrorContains(t, err, "successful draft")
		ctx["upstreamModel"] = alias
		draftReceipt := ctx["originTasks"].([]any)[0].(object)["data"].(object)
		draftReceipt["draft"] = false
		_, err = call("buildSubmitRequest", ctx)
		require.ErrorContains(t, err, "successful draft")
		draftReceipt["draft"] = true
		delete(draftReceipt, "model")
		_, err = call("buildSubmitRequest", ctx)
		require.ErrorContains(t, err, "successful draft")
	})
	t.Run("parameter errors rejected before billing", func(t *testing.T) {
		for _, extra := range []object{
			{"watermark": "false"}, {"generate_audio": 1}, {"draft": true, "resolution": "720p"},
			{"ratio": "square"}, {"seed": 2147483648}, {"seed": nil}, {"duration": -2},
			{"duration": 1.5}, {"seconds": 4}, {"image_urls": []string{"https://example.org/image.png"}},
			{"callback_url": "https://example.org/callback"}, {"seed": -2},
			{"return_last_frame": "false"}, {"execution_expires_after": 3599}, {"execution_expires_after": 259201},
			{"priority": 10}, {"priority": false}, {"safety_identifier": "value\nother"}, {"output_format": "avi"},
			{"service_tier": "other"}, {"tools": []any{object{"type": "other"}}}, {"omni_reference_task_type": "edit"},
		} {
			extra["content"] = text
			_, err := call("extractUsage", contextFor(extra))
			require.Error(t, err, "%v", extra)
		}
		ctx := contextFor(object{"content": text, "draft": true})
		ctx["model"] = "seedance-2-0"
		_, err := call("extractUsage", ctx)
		require.ErrorContains(t, err, "requires Seedance 2.5")
	})
	t.Run("native media must be verified before submission", func(t *testing.T) {
		ctx := contextFor(object{"content": []any{object{"type": "image_url", "image_url": object{"url": "asset://asset-demo"}, "role": "reference_image"}}})
		_, err := call("buildSubmitRequest", ctx)
		require.ErrorContains(t, err, "not verified")
		ctx = contextFor(object{"content": []any{object{"type": "video_url", "video_url": object{"url": "https://example.org/video.mp4"}}}})
		_, err = call("extractUsage", ctx)
		require.ErrorContains(t, err, "Unsupported reference role")
	})
	t.Run("all five models support native public videos and per-channel asset permissions", func(t *testing.T) {
		public, asset := "https://media.example/clip.mp4", "asset://asset-client-video"
		part := func(uri string) object {
			return object{"type": "video_url", "role": "reference_video", "video_url": object{"url": uri}}
		}
		sign := func(separator string, urls ...string) string {
			material := fmt.Sprintf("%x", sha256.Sum256([]byte("example"))) + separator + strings.Join(urls, "\n")
			return fmt.Sprintf("%x", sha256.Sum256([]byte(material)))
		}
		for _, tc := range []struct {
			family, version string
			limit           int
		}{
			{"seedance-2-0", "260128", 3}, {"seedance-2-0-fast", "260128", 3},
			{"seedance-2-0-mini", "260615", 3}, {"seedance-2-5", "260628", 10},
			{"seedance-2-5-flash", "261115", 5},
		} {
			t.Run(tc.family, func(t *testing.T) {
				videos := []any{part(public)}
				body := object{"content": videos, "resolution": "720p", "duration": 4}
				ctx := contextFor(body)
				ctx["model"], ctx["upstreamModel"] = "doubao-"+tc.family+"-"+tc.version, tc.family
				facts, err := call("extractUsage", ctx)
				require.NoError(t, err)
				assert.JSONEq(t, `{"tokens":87300,"resolution":"720p","video_input":true}`, jsonText(t, facts))
				ctx["requestHeaders"] = object{"X-Modelspan-Metered-Images": sign("\n", public)}
				_, err = call("buildSubmitRequest", ctx)
				require.ErrorContains(t, err, "not verified")
				ctx["requestHeaders"] = object{"X-Modelspan-Metered-Images": sign("\nreference_video\n", public)}
				submit, err := call("buildSubmitRequest", ctx)
				require.NoError(t, err)
				assert.Equal(t, videos, submit["body"].(object)["content"])
				assert.NotContains(t, submit["body"].(object), "video_input")
				for len(videos) < tc.limit {
					videos = append(videos, part(public))
				}
				body["content"] = videos
				_, err = call("extractUsage", ctx)
				require.NoError(t, err)
				body["content"] = append(videos, part(public))
				_, err = call("extractUsage", ctx)
				require.ErrorContains(t, err, "Too many reference")
				body["content"] = []any{part(asset)}
				ctx["requestHeaders"] = object{"X-Modelspan-Metered-Images": sign("\nreference_video\n", asset)}
				_, err = call("extractUsage", ctx)
				require.ErrorContains(t, err, "public HTTPS")
				_, err = call("buildSubmitRequest", ctx)
				require.ErrorContains(t, err, "public HTTPS")
				ctx["config"] = object{"videoAssetModels": object{tc.family: true}}
				submit, err = call("buildSubmitRequest", ctx)
				require.NoError(t, err)
				assert.Equal(t, body["content"], submit["body"].(object)["content"])
				receipt := object{"status": "succeeded", "usage": object{"total_tokens": 173700}}
				finalFacts, err := call("extractUsageOnComplete", ctx, object{"status": "SUCCESS"}, receipt)
				require.NoError(t, err)
				assert.JSONEq(t, `{"tokens":173700}`, jsonText(t, finalFacts))
			})
		}
	})
	t.Run("video role, compatible references, and editing constraints", func(t *testing.T) {
		video := object{"type": "video_url", "role": "reference_video", "video_url": object{"url": "https://media.example/a.mp4"}}
		image := object{"type": "image_url", "role": "first_frame", "image_url": object{"url": "https://media.example/a.png"}}
		audio := object{"type": "audio_url", "role": "reference_audio", "audio_url": object{"url": "https://media.example/a.mp3"}}
		ctx := contextFor(object{"content": []any{video, audio}})
		ctx["model"] = "seedance-2-0"
		_, err := call("extractUsage", ctx)
		require.NoError(t, err)
		ctx["requestBody"] = object{"content": []any{video, image}}
		_, err = call("extractUsage", ctx)
		require.ErrorContains(t, err, "without other references")
		for _, mode := range []string{"edit", "extend"} {
			param := object{"content": []any{video}, "omni_reference_task_type": mode, "duration": 4}
			ctx["model"], ctx["requestBody"] = model, param
			_, err = call("extractUsage", ctx)
			require.ErrorContains(t, err, "adaptive ratio")
			param["ratio"] = "adaptive"
			_, err = call("extractUsage", ctx)
			if mode == "edit" {
				require.ErrorContains(t, err, "duration -1")
				param["duration"] = -1
				_, err = call("extractUsage", ctx)
			}
			require.NoError(t, err)
		}
	})
	t.Run("draft finals retain the video tariff after the draft receipt replaces its inputs", func(t *testing.T) {
		source := object{"content": []any{object{"type": "video_url", "role": "reference_video", "video_url": object{"url": "https://media.example/a.mp4"}}}, "draft": true}
		intent, err := plugin.Engine.CallPath(t.Context(), "protocols", []string{"openai_video", "decodeRequest"},
			object{"model": model, "body": object{"kind": "json", "value": source}})
		require.NoError(t, err)
		require.Equal(t, "draft_with_video", intent.(object)["action"])
		ctx := contextFor(object{"content": []any{object{"type": "draft_task", "draft_task": object{"id": "task_draft"}}}, "resolution": "4k"})
		ctx["originTasks"] = []any{object{"taskId": "task_draft", "upstreamTaskId": "provider-id", "status": "SUCCESS",
			"action": intent.(object)["action"], "data": object{"model": alias, "duration": 4}}}
		facts, err := call("extractUsage", ctx)
		require.NoError(t, err)
		assert.JSONEq(t, `{"tokens":785700,"resolution":"4k","video_input":true}`, jsonText(t, facts))
		_, err = call("buildSubmitRequest", ctx)
		require.NoError(t, err)
	})
}

func jsonText(t *testing.T, v any) string {
	t.Helper()
	data, err := common.Marshal(v)
	require.NoError(t, err)
	return string(data)
}
