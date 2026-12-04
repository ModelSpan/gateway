const taskPath = "/api/v1/private/sd2/generations/tasks";
const checkedImages = "X-Modelspan-Metered-Images";
const pixels20 = { "480p": 428544, "720p": 921600, "1080p": 2073600 };
const pixels25 = { ...pixels20, "480p": 409920, "4k": 3840 * 2160 };
const models = {
  "seedance-2-0": { upstream: "doubao-seedance-2-0-260128", maxSeconds: 15, defaultSeconds: 4, maxImages: 9, pixels: pixels20 },
  "seedance-2-5": { upstream: "doubao-seedance-2-5-260628", maxSeconds: 30, defaultSeconds: 5, maxImages: 30, pixels: pixels25 },
};
const statuses = { queued: "QUEUED", running: "IN_PROGRESS", succeeded: "SUCCESS", failed: "FAILURE", cancelled: "FAILURE", expired: "FAILURE" };
const requestFields = ["model", "prompt", "seconds", "duration", "resolution", "image_urls", "n"];
const example720p = { label: "720p · 5s", facts: { tokens: 108900, resolution: "720p" } };

function usageSchema(pixels) {
  return {
    tokens: { type: "number", unit: "token", description: { en: "Video generation token price", zh: "视频生成 token 单价" } },
    resolution: { enum: Object.keys(pixels), description: { en: "Output resolution", zh: "输出分辨率" } },
  };
}

export const meta = {
  apiVersion: 1,
  key: "seedance-metered",
  name: "Seedance Video",
  version: "1.1.1",
  description: {
    en: "Seedance text and reference-image video with token billing",
    zh: "支持文生视频、参考图和按 token 计费的 Seedance 视频生成",
  },
  author: { name: "ModelSpan" },
  baseUrl: "https://corp.tokenstack.cc",
  models: Object.keys(models),
  fetchMode: "per_task",
  protocols: ["openai_video"],
  usageSchema: usageSchema(pixels20),
  usageExamples: [example720p],
  usageProfiles: [{
    models: ["seedance-2-5"],
    schema: usageSchema(pixels25),
    examples: [example720p, { label: "4K · 4s", facts: { tokens: 785700, resolution: "4k" } }],
  }],
};

function modelSpec(model) {
  if (Object.prototype.hasOwnProperty.call(models, model)) return models[model];
  const mapped = Object.values(models).find((spec) => spec.upstream === model);
  if (mapped) return mapped;
  throw new Error("Unsupported video model");
}

function normalizeRequest(request, spec) {
  if (!request || typeof request !== "object" || Array.isArray(request) ||
      Object.keys(request).some((field) => !requestFields.includes(field))) {
    throw new Error("Use prompt, seconds, resolution and supported reference images");
  }
  if (typeof request.prompt !== "string" || !request.prompt.trim() || request.prompt.length > 4000) {
    throw new Error("Use a non-empty video prompt of at most 4000 characters");
  }
  if (request.n !== undefined && request.n !== 1) {
    throw new Error("Only one video can be generated per request");
  }
  const duration = request.seconds ?? request.duration ?? spec.defaultSeconds;
  if (!Number.isInteger(duration) || duration < 4 || duration > spec.maxSeconds ||
      (request.duration !== undefined && request.duration !== duration)) {
    throw new Error("Video duration must be a consistent integer from 4 to " + spec.maxSeconds + " seconds");
  }
  const resolution = String(request.resolution ?? "480p").toLowerCase();
  if (!Object.prototype.hasOwnProperty.call(spec.pixels, resolution)) {
    const allowed = Object.keys(spec.pixels);
    throw new Error("Use " + allowed.slice(0, -1).join(", ") + " or " + allowed[allowed.length - 1] + " for this model");
  }
  const images = request.image_urls;
  if (images !== undefined && (!Array.isArray(images) || images.length === 0 || images.length > spec.maxImages ||
      images.some((image) => typeof image !== "string" || !/^(https:\/\/|asset:\/\/)[^\s\\]+$/.test(image)))) {
    throw new Error("Use up to " + spec.maxImages + " HTTPS image URLs or registered image references");
  }
  if (spec.maxSeconds === 30 && images) {
    const assets = images.filter((image) => image.startsWith("asset://"));
    if (new Set(assets).size !== assets.length) {
      throw new Error("Use each registered image at most once per video");
    }
  }
  return { prompt: request.prompt, duration, resolution, images };
}

export function buildSubmitRequest(ctx) {
  const spec = modelSpec(ctx.upstreamModel || ctx.model);
  const { prompt, duration, resolution, images } = normalizeRequest(ctx.requestBody, spec);
  if (images) {
    const marker = utils.sha256(utils.sha256(ctx.apiKey) + "\n" + images.join("\n"));
    if (!ctx.requestHeaders?.[checkedImages]?.split(",").includes(marker)) {
      throw new Error("The reference images were not verified for this channel");
    }
  }
  const content = [{ type: "text", text: prompt }];
  for (const url of images || []) {
    content.push({ type: "image_url", image_url: { url }, role: "reference_image" });
  }
  return {
    url: ctx.baseUrl.replace(/\/+$/, "") + taskPath,
    method: "POST",
    headers: { Authorization: "Bearer " + ctx.apiKey, "Content-Type": "application/json" },
    body: { model: spec.upstream, content, duration, resolution },
  };
}

export function extractUsage(ctx) {
  if (ctx.usagePurpose === "billing_ratios") {
    throw new Error("This video channel requires token expression pricing");
  }
  const spec = modelSpec(ctx.upstreamModel || ctx.model);
  const { duration, resolution } = normalizeRequest(ctx.requestBody, spec);
  return { tokens: Math.ceil(spec.pixels[resolution] * (24 * duration + 1) / 1024), resolution };
}

export function parseSubmitResponse(ctx, response) {
  const id = response.body?.id;
  if (typeof id !== "string" || !/^[A-Za-z0-9_-]{1,96}$/.test(id)) {
    throw new Error("The video service did not return a valid task ID");
  }
  return { taskId: id, taskData: {} };
}

export function buildQueryRequest(ctx) {
  return {
    url: ctx.baseUrl.replace(/\/+$/, "") + taskPath + "/" + encodeURIComponent(ctx.taskId),
    method: "GET",
    headers: { Authorization: "Bearer " + ctx.apiKey },
  };
}

export function parseTaskResult(ctx, body) {
  const status = Object.prototype.hasOwnProperty.call(statuses, body?.status) ? statuses[body.status] : "UNKNOWN";
  return status === "FAILURE" ? { status, reason: "Video generation failed" } : { status };
}

export function extractUsageOnComplete(ctx, result, body) {
  if (body?.status !== "succeeded") return {};
  const tokens = body.usage?.total_tokens;
  return Number.isSafeInteger(tokens) && tokens > 0 ? { tokens } : {};
}

function resultVideoURL(data) {
  const url = data?.content?.video_url;
  return typeof url === "string" &&
    /^https:\/\/[a-z0-9-]+\.tos-cn-beijing\.volces\.(com|cn)\/[^\s\\]+$/i.test(url) ? url : undefined;
}

export function listArtifacts(task) {
  return task.status === "SUCCESS" && resultVideoURL(task.data)
    ? [{ key: "video", type: "video", mimeType: "video/mp4" }]
    : [];
}

export function buildContentRequest(ctx) {
  const url = resultVideoURL(ctx.data);
  if (ctx.artifactKey !== "video" || !url) {
    throw new Error("Video content is unavailable");
  }
  return { url, method: ctx.clientRequest.method === "HEAD" ? "HEAD" : "GET", credentialless: true };
}

export const protocols = {
  openai_video: {
    decodeRequest(ctx) {
      if (ctx.body?.kind !== "json") {
        throw new Error("Use a JSON video request");
      }
      const body = ctx.body.value;
      const request = normalizeRequest(body, modelSpec(ctx.model));
      return { kind: "submit", model: ctx.model, action: request.images ? "reference" : "text_to_video", requestBody: body };
    },
    render(ctx, task) {
      if (task.status !== "SUCCESS") return {};
      const url = resultVideoURL(task.data);
      const officialBucket = /^https:\/\/(?:ark-acg-cn-beijing|ark-content-generation(?:-v2)?-cn-beijing)\.tos-cn-beijing\.volces\.com\//i;
      return url && officialBucket.test(url) ? { video_url: url } : {};
    },
  },
};
