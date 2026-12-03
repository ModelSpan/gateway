const base2Model = "seedance-2-0-official";
const standardResolutions = ["480p", "720p", "1080p", "4k"];
const compactResolutions = ["480p", "720p"];
const models = {
  "seedance-2-0": { upstream: base2Model, quality: "标准", resolutions: standardResolutions, maxSeconds: 15, defaultSeconds: 4 },
  "seedance-2-0-mini": { upstream: base2Model, quality: "mini", resolutions: compactResolutions, maxSeconds: 15, defaultSeconds: 4 },
  "seedance-2-0-fast": { upstream: base2Model, quality: "fast", resolutions: compactResolutions, maxSeconds: 15, defaultSeconds: 4 },
  "seedance-2-5": { upstream: "seedance-2-5", resolutions: standardResolutions, maxSeconds: 30, defaultSeconds: 5 },
  "seedance-2-5-flash": { upstream: "seedance-2-5-flash", resolutions: ["480p", "720p", "1080p"], maxSeconds: 30, defaultSeconds: 5 },
};
const seconds = {
  type: "number",
  unit: "second",
  description: { en: "Video generation unit price", zh: "视频生成单价" },
};
const resolutionDescription = { en: "Output resolution", zh: "输出分辨率" };
const requestFields = ["model", "prompt", "seconds", "duration", "resolution", "n", "image_urls"];
const statuses = {
  pending: "QUEUED",
  queued: "QUEUED",
  submitted: "SUBMITTED",
  processing: "IN_PROGRESS",
  running: "IN_PROGRESS",
  in_progress: "IN_PROGRESS",
  completed: "SUCCESS",
  succeeded: "SUCCESS",
  failed: "FAILURE",
  cancelled: "FAILURE",
  canceled: "FAILURE",
  expired: "FAILURE",
};

export const meta = {
  apiVersion: 1,
  key: "ruty-video",
  name: "Ruty Video",
  version: "1.3.0",
  description: {
    en: "Seedance text and reference-image video via Ruty",
    zh: "通过 Ruty 使用 Seedance 文生视频和参考图生成",
  },
  author: { name: "Token Galaxy" },
  website: "https://www.ruty.ai/models",
  baseUrl: "https://www.ruty.ai",
  models: Object.keys(models),
  fetchMode: "per_task",
  protocols: ["openai_video"],
  usageSchema: { seconds, resolution: { enum: standardResolutions, description: resolutionDescription } },
  usageProfiles: [
    { models: ["seedance-2-0-mini", "seedance-2-0-fast"], schema: { seconds, resolution: { enum: compactResolutions, description: resolutionDescription } } },
    { models: ["seedance-2-5-flash"], schema: { seconds, resolution: { enum: models["seedance-2-5-flash"].resolutions, description: resolutionDescription } } },
  ],
};

function specFor(model) {
  if (!Object.prototype.hasOwnProperty.call(models, model)) {
    throw new Error("Unsupported Ruty model");
  }
  return models[model];
}

function normalizeRequest(request, spec, checkedImages) {
  if (!request || typeof request !== "object" || Array.isArray(request)) {
    throw new Error("A JSON video request is required");
  }
  if (Object.keys(request).some((field) => !requestFields.includes(field))) {
    throw new Error("Use prompt, seconds, resolution and supported reference images");
  }
  if (typeof request.prompt !== "string" || !request.prompt.trim()) {
    throw new Error("A video prompt is required");
  }
  if (request.n !== undefined && request.n !== 1) {
    throw new Error("Only one video can be generated per request");
  }

  const seconds = request.seconds ?? request.duration ?? spec.defaultSeconds;
  if (!Number.isInteger(seconds) || seconds < 4 || seconds > spec.maxSeconds ||
      (request.duration !== undefined && request.duration !== seconds)) {
    throw new Error("Video duration must be a consistent integer from 4 to " + spec.maxSeconds + " seconds");
  }
  const resolution = String(request.resolution ?? "480p").toLowerCase();
  if (!spec.resolutions.includes(resolution)) {
    throw new Error("Resolution must be " + spec.resolutions.join(", "));
  }
  const images = request.image_urls;
  if (images !== undefined) {
    const limit = spec.upstream === base2Model ? 9 :
      spec.upstream === "seedance-2-5-flash" && resolution === "1080p" ? 10 : 30;
    if (!checkedImages || !Array.isArray(images) ||
        images.length < 1 || images.length > limit || images.some((image) =>
          typeof image !== "string" || !/^(https:\/\/|asset:\/\/)[^\s]+$/.test(image))) {
      throw new Error("Use verified reference images within the selected model and resolution limit");
    }
  }
  return { prompt: request.prompt, seconds, resolution, ...(images === undefined ? {} : { image_urls: images }) };
}

function taskBody(body) {
  return body?.data && typeof body.data === "object" ? body.data : {};
}

function mediaURLs(body) {
  const task = taskBody(body);
  const output = task.output_result || {};
  // Preserve the entire provider signature. The host check also prevents
  // returning or proxying a URL with an unexpected origin.
  const original = [output.original_video_url, task.video_url, output.video_url].find((url) =>
    typeof url === "string" &&
    /^https:\/\/[a-z0-9-]+\.tos-cn-[a-z0-9-]+\.volces\.(com|cn)\/[^\s\\]+$/i.test(url)
  );
  const backup = output.delivery_video_url;
  const delivery = typeof backup === "string" &&
    /^https:\/\/media\.reelmind\.ai\/[^\s\\]+$/i.test(backup) ? backup : undefined;
  return { original, delivery };
}

export function buildSubmitRequest(ctx) {
  const spec = specFor(ctx.upstreamModel || ctx.model);
  const checkedImages = ctx.requestHeaders?.["X-Modelspan-Verified-Images"];
  const { prompt, seconds, resolution, image_urls } = normalizeRequest(ctx.requestBody, spec, checkedImages);
  if (image_urls && checkedImages !== utils.sha256(utils.sha256(ctx.apiKey) + "\n" + image_urls.join("\n"))) {
    throw new Error("The reference images were not verified for this channel credential");
  }
  if (!ctx.publicTaskId) {
    throw new Error("A gateway task ID is required for Ruty submission");
  }
  const body = { model_id: spec.upstream, prompt, duration: seconds, resolution };
  if (spec.quality) body.quality = spec.quality;
  if (image_urls) {
    body.mode = "reference";
    body.image_urls = image_urls;
  }
  return {
    url: ctx.baseUrl.replace(/\/+$/, "") + "/v1/videos",
    method: "POST",
    headers: {
      Authorization: "Bearer " + ctx.apiKey,
      "Content-Type": "application/json",
      "Idempotency-Key": ctx.publicTaskId,
    },
    body,
  };
}

export function extractUsage(ctx) {
  if (ctx.usagePurpose === "billing_ratios") {
    throw new Error("Ruty video requires expression pricing");
  }
  const { seconds, resolution } = normalizeRequest(ctx.requestBody, specFor(ctx.upstreamModel || ctx.model), ctx.requestHeaders?.["X-Modelspan-Verified-Images"]);
  // Ruty text and image-reference generation both bill output seconds and resolution.
  return { seconds, resolution };
}

export function parseSubmitResponse(ctx, response) {
  const taskId = taskBody(response.body).task_id;
  if (typeof taskId !== "string" || !taskId || taskId.length > 256) {
    throw new Error("Ruty did not return a task ID");
  }
  return { taskId, taskData: {} };
}

export function buildQueryRequest(ctx) {
  if (!ctx.taskId) throw new Error("Missing Ruty task ID");
  return {
    url: ctx.baseUrl.replace(/\/+$/, "") + "/v1/videos/" + encodeURIComponent(ctx.taskId),
    method: "GET",
    headers: { Authorization: "Bearer " + ctx.apiKey },
  };
}

export function parseTaskResult(ctx, body) {
  const task = taskBody(body);
  const status = Object.prototype.hasOwnProperty.call(statuses, task.status) ? statuses[task.status] : "UNKNOWN";
  if (status === "FAILURE") return { status, reason: "Ruty video generation failed" };
  if (status === "UNKNOWN") return { status, reason: "Unrecognized Ruty video task response" };
  const progress = task.progress;
  if (status !== "SUCCESS" && Number.isInteger(progress) && progress >= 0 && progress < 100) {
    return { status, progress: progress + "%" };
  }
  return { status };
}

export function listArtifacts(task) {
  const { original, delivery } = mediaURLs(task.data);
  return task.status === "SUCCESS" && (original || delivery)
    ? [{ key: "video", type: "video", mimeType: "video/mp4" }]
    : [];
}

export function buildContentRequest(ctx) {
  const { original, delivery } = mediaURLs(ctx.data);
  if (ctx.artifactKey !== "video" || !(original || delivery)) {
    throw new Error("Ruty video artifact is unavailable");
  }
  return {
    url: delivery || original,
    method: ctx.clientRequest.method === "HEAD" ? "HEAD" : "GET",
    credentialless: true,
  };
}

export const protocols = {
  openai_video: {
    decodeRequest(ctx) {
      if (ctx.body?.kind !== "json") {
        throw new Error("Use a JSON request with a supported Seedance model");
      }
      const requestBody = normalizeRequest(ctx.body.value, specFor(ctx.upstreamModel || ctx.model), ctx.requestHeaders?.["X-Modelspan-Verified-Images"]);
      return { kind: "submit", model: ctx.model, action: requestBody.image_urls ? "reference" : "text_to_video", requestBody };
    },
    render(ctx, task) {
      if (task.status !== "SUCCESS") return {};
      const { original, delivery } = mediaURLs(task.data);
      const result = {};
      if (original) result.video_url = original;
      if (delivery) result.delivery_video_url = delivery;
      return result;
    },
  },
};
