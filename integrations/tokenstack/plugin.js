const providerTaskPath = "/api/v1/private/sd2/generations/tasks";
const arkOrigin = "https://ark.cn-beijing.volces.com";
const arkTaskPath = "/api/v3/contents/generations/tasks";
const checkedImages = "X-Modelspan-Metered-Images";
const pixels20Low = { "480p": 864 * 496, "720p": 1280 * 720 };
const pixels25Low = { ...pixels20Low, "480p": 854 * 480 };
const series20 = { series: "2.0", maxSeconds: 15, defaultSeconds: 4, maxImages: 9, maxAudio: 3, maxVideos: 3 };
const series25 = { series: "2.5", maxSeconds: 30, defaultSeconds: 5 };
const models = {
  "seedance-2-0": { ...series20, pixels: { ...pixels20Low, "1080p": 1920 * 1080 } },
  "seedance-2-0-fast": { ...series20, pixels: pixels20Low },
  "seedance-2-0-mini": { ...series20, pixels: pixels20Low },
  "seedance-2-5": { ...series25, maxImages: 30, maxAudio: 10, maxVideos: 10, supportsDraft: true,
    pixels: { ...pixels25Low, "1080p": 1920 * 1080, "4k": 3840 * 2160 } },
  "seedance-2-5-flash": { ...series25, maxImages: 10, maxAudio: 5, maxVideos: 5, pixels: pixels25Low },
};
// The pricing editor looks up exact public IDs. Channel mappings separately
// choose which model name is sent with a generation request.
const officialVariantIDs = [
  "doubao-seedance-2-0-fast-260128", "doubao-seedance-2-0-mini-260615", "doubao-seedance-2-5-flash-261115",
];
const statuses = { queued: "QUEUED", running: "IN_PROGRESS", succeeded: "SUCCESS", failed: "FAILURE", cancelled: "FAILURE", expired: "FAILURE" };
const optionFields = ["ratio", "seed", "generate_audio", "watermark", "draft"];
const arkOptions = [...optionFields, "return_last_frame", "output_format", "execution_expires_after",
  "omni_reference_task_type", "priority", "safety_identifier", "service_tier", "tools"];
const requestFields = ["model", "prompt", "seconds", "duration", "resolution", "image_urls", "n", ...optionFields];
const arkFields = ["model", "content", "duration", "resolution", ...arkOptions];
const ratios = ["adaptive", "21:9", "16:9", "4:3", "1:1", "3:4", "9:16"];
const cgtID = /^cgt-[0-9]{14}-[A-Za-z0-9]+$/;

const example720p = { label: "720p · 5s", facts: { tokens: 108900, resolution: "720p", video_input: false } };
const exampleReference = { label: "720p · reference video", facts: { tokens: 173700, resolution: "720p", video_input: true } };

function usageSchema(pixels) {
  return {
    tokens: { type: "number", unit: "token", description: { en: "Video generation token price", zh: "视频生成 token 单价" } },
    resolution: { enum: Object.keys(pixels), description: { en: "Output resolution", zh: "输出分辨率" } },
    video_input: { type: "boolean", description: { en: "Includes a reference video", zh: "含参考视频输入" } },
  };
}

export const meta = {
  apiVersion: 1,
  key: "seedance-metered",
  name: "Seedance Video",
  version: "1.6.0",
  description: {
    en: "Seedance video generation with image, video and audio references and token billing",
    zh: "支持图像、视频和音频参考，按 token 计费的 Seedance 视频生成",
  },
  author: { name: "ModelSpan" },
  baseUrl: "https://corp.tokenstack.cc",
  channelConfig: {
    type: "object",
    properties: {
      videoAssetModels: { type: "object", title: { en: "Registered assets for video reference by model", zh: "按模型启用视频参考任务的素材库" },
        additionalProperties: { type: "boolean", title: { en: "Allow registered assets", zh: "允许引用素材库" } } },
    },
  },
  models: [...Object.keys(models), ...officialVariantIDs],
  fetchMode: "per_task",
  protocols: ["openai_video"],
  usageSchema: usageSchema(models["seedance-2-5"].pixels),
  usageExamples: [example720p, exampleReference, { label: "4K · 4s", facts: { tokens: 785700, resolution: "4k", video_input: false } }],
  usageProfiles: [
    { models: ["seedance-2-0"], schema: usageSchema(models["seedance-2-0"].pixels), examples: [example720p, exampleReference] },
    { models: ["seedance-2-0-fast", "seedance-2-0-mini", "seedance-2-5-flash", ...officialVariantIDs],
      schema: usageSchema(pixels20Low), examples: [example720p, exampleReference] },
  ],
};

function modelFamily(model) {
  if (Object.prototype.hasOwnProperty.call(models, model)) return model;
  const match = /^doubao-(seedance-2-[05](?:-fast|-mini|-flash)?)-[0-9]{6}$/.exec(model);
  if (match && Object.prototype.hasOwnProperty.call(models, match[1])) return match[1];
}

function taskEndpoint(ctx) {
  const base = ctx.baseUrl.replace(/\/+$/, "");
  return base + (base === arkOrigin ? arkTaskPath : providerTaskPath);
}

function mappedModel(ctx) {
  const upstream = ctx.upstreamModel || ctx.model;
  // Versioned names identify capabilities. An opaque deployment ID inherits
  // them from the public model. The channel controls the exact outgoing ID.
  const family = modelFamily(upstream) || (!/^(?:doubao-)?seedance-/i.test(upstream) && modelFamily(ctx.model));
  if (!family) throw new Error("Unsupported video model");
  return { spec: models[family], upstream, family };
}

function onlyFields(object, fields) {
  return object !== null && typeof object === "object" && !Array.isArray(object) &&
    Object.keys(object).every((key) => fields.includes(key));
}

function mediaReference(value) {
  return typeof value === "string" && /^(https:\/\/|asset:\/\/)[^\s\\]+$/.test(value);
}

function validPrompt(prompt) {
  return typeof prompt === "string" && !!prompt.trim() && prompt.length <= 4000;
}

function legacyContent(request, spec) {
  if (!validPrompt(request.prompt)) {
    throw new Error("Use a non-empty video prompt of at most 4000 characters");
  }
  if (request.n !== undefined && request.n !== 1) {
    throw new Error("Only one video can be generated per request");
  }
  const content = [{ type: "text", text: request.prompt }];
  if (request.image_urls !== undefined) {
    const images = request.image_urls;
    if (!Array.isArray(images) || images.length === 0 || images.length > spec.maxImages || !images.every(mediaReference)) {
      throw new Error("Use up to " + spec.maxImages + " HTTPS image URLs or registered image references");
    }
    for (const url of images) content.push({ type: "image_url", image_url: { url }, role: "reference_image" });
  }
  return content;
}

function inspectContent(content, spec) {
  if (!Array.isArray(content) || content.length === 0 || content.length > spec.maxImages + spec.maxAudio + spec.maxVideos + 1) {
    throw new Error("Provide a non-empty, supported content array");
  }
  const media = [];
  const roles = [];
  let textCount = 0;
  let imageCount = 0;
  let audioCount = 0;
  let videoCount = 0;
  let draftID;
  for (const part of content) {
    switch (part?.type) {
      case "text":
        if (!onlyFields(part, ["type", "text"]) || !validPrompt(part.text) || ++textCount > 1) {
          throw new Error("Provide at most one non-empty text prompt of up to 4000 characters");
        }
        break;
      case "draft_task":
        if (content.length !== 1 || !onlyFields(part, ["type", "draft_task"]) ||
            !onlyFields(part.draft_task, ["id"]) || typeof part.draft_task.id !== "string" ||
            !/^task_[A-Za-z0-9_-]{1,96}$/.test(part.draft_task.id)) {
          throw new Error("Submit the completed draft as the only content item");
        }
        draftID = part.draft_task.id;
        break;
      case "video_url":
      case "audio_url":
      case "image_url": {
        const type = part.type;
        if (!onlyFields(part, ["type", type, "role"]) || !onlyFields(part[type], ["url"]) ||
            !mediaReference(part[type].url)) {
          throw new Error("Use an HTTPS URL or a registered asset for each reference");
        }
        const isImage = type === "image_url";
        const allowed = isImage ? ["first_frame", "last_frame", "reference_image"]
          : [type === "video_url" ? "reference_video" : "reference_audio"];
        if ((!isImage || part.role !== undefined) && !allowed.includes(part.role)) throw new Error("Unsupported reference role");
        roles.push(part.role || "first_frame");
        media.push(part[type].url);
        if (isImage) imageCount++;
        else if (type === "video_url") videoCount++;
        else audioCount++;
        break;
      }
      default:
        throw new Error("Unsupported video content type");
    }
  }
  const is25 = spec.series === "2.5";
  if (imageCount > spec.maxImages || audioCount > spec.maxAudio || videoCount > spec.maxVideos) throw new Error("Too many reference media items");
  if (!is25 && audioCount && !imageCount && !videoCount) throw new Error("Include a reference image or video with audio on this model");
  const frames = roles.filter((role) => role === "first_frame" || role === "last_frame");
  if (frames.length && (frames.length !== media.length || new Set(frames).size !== frames.length ||
      !frames.includes("first_frame"))) {
    throw new Error("Use a first frame or a first and last frame without other references");
  }
  if (is25) {
    const assets = media.filter((url) => url.startsWith("asset://"));
    if (new Set(assets).size !== assets.length) throw new Error("Use each registered asset at most once per video");
  }
  return { media, draftID, videoInput: videoCount > 0, hasFrames: frames.length > 0 };
}

function normalizeRequest(request, spec, allowVideoAssets = true) {
  const ark = request?.content !== undefined;
  if (!onlyFields(request, ark ? arkFields : requestFields)) {
    throw new Error("Unsupported video parameter; use the Ark endpoint for callback_url");
  }
  const content = ark ? request.content : legacyContent(request, spec);
  const { media, draftID, hasFrames, videoInput } = inspectContent(content, spec);
  if (videoInput && !allowVideoAssets && media.some((url) => url.startsWith("asset://"))) {
    throw new Error("Use public HTTPS media URLs for reference-video tasks on this model");
  }
  for (const name of ["generate_audio", "watermark", "draft", "return_last_frame"]) {
    if (request[name] !== undefined && typeof request[name] !== "boolean") throw new Error(name + " must be a boolean");
  }
  if (request.seed !== undefined && (!Number.isInteger(request.seed) || request.seed < -1 || request.seed > 2147483647)) {
    throw new Error("seed must be an integer between -1 and 2147483647");
  }
  if (request.ratio !== undefined && !ratios.includes(request.ratio)) throw new Error("Unsupported video ratio");
  const is25 = spec.series === "2.5";
  if (request.output_format !== undefined && (!is25 || !["mp4", "mov"].includes(request.output_format))) {
    throw new Error("output_format must be mp4 or mov on Seedance 2.5");
  }
  if (request.execution_expires_after !== undefined && (!Number.isInteger(request.execution_expires_after) ||
      request.execution_expires_after < 3600 || request.execution_expires_after > 259200)) {
    throw new Error("execution_expires_after must be an integer between 3600 and 259200 seconds");
  }
  if (request.priority !== undefined && (!Number.isInteger(request.priority) || request.priority < 0 || request.priority > 9)) {
    throw new Error("priority must be an integer between 0 and 9");
  }
  if (request.safety_identifier !== undefined && (typeof request.safety_identifier !== "string" ||
      !/^[\x20-\x7e]{1,64}$/.test(request.safety_identifier))) {
    throw new Error("safety_identifier must be an ASCII string of up to 64 characters");
  }
  if (request.omni_reference_task_type !== undefined) {
    if (!is25 || !["auto", "reference", "edit", "extend"].includes(request.omni_reference_task_type)) {
      throw new Error("Unsupported omni_reference_task_type for this model");
    }
    if (["edit", "extend"].includes(request.omni_reference_task_type)) {
      if (!videoInput) throw new Error("Video editing and extension require a reference video");
      if (request.ratio !== "adaptive") throw new Error("Use adaptive ratio for video editing and extension");
      if (request.omni_reference_task_type === "edit" && request.duration !== -1) {
        throw new Error("Use duration -1 for video editing");
      }
    }
  }
  if (request.service_tier !== undefined && !["default", "flex"].includes(request.service_tier)) {
    throw new Error("Unsupported service_tier");
  }
  if (request.tools !== undefined && (!Array.isArray(request.tools) || request.tools.length > 1 ||
      !request.tools.every((tool) => onlyFields(tool, ["type"]) && tool.type === "web_search"))) {
    throw new Error("The only supported tool is web_search");
  }
  if (is25 && hasFrames && request.ratio !== undefined && request.ratio !== "adaptive") {
    throw new Error("Use adaptive ratio for first or last frames on this model");
  }
  if ((request.draft === true || draftID) && !spec.supportsDraft) throw new Error("Draft generation requires Seedance 2.5 Standard");
  if (draftID && request.draft === true) throw new Error("A final video requires draft to be false or omitted");
  // The Ark gateway handles callback_url before dispatching to this driver.
  if (draftID && !onlyFields(request, ["model", "content", "draft", "watermark", "resolution", "output_format",
      "return_last_frame", "execution_expires_after", "service_tier", "priority", "safety_identifier"])) {
    throw new Error("A final video inherits its generation parameters from the draft");
  }
  // The native gateway requires a final resolution; /v1/videos defaults to 1080p.
  const defaultResolution = draftID ? "1080p" : request.draft ? "480p" : ark ? "720p" : "480p";
  const resolution = request.resolution === undefined ? defaultResolution :
    typeof request.resolution === "string" ? request.resolution.toLowerCase() : "";
  if (draftID && !["1080p", "4k"].includes(resolution)) {
    throw new Error("Specify 1080p or 4k resolution for a final video from a draft");
  }
  if (!Object.prototype.hasOwnProperty.call(spec.pixels, resolution)) {
    const allowed = Object.keys(spec.pixels);
    throw new Error("Use " + allowed.slice(0, -1).join(", ") + " or " + allowed[allowed.length - 1] + " for this model");
  }
  if (request.draft && resolution !== "480p") throw new Error("A draft requires 480p resolution");
  const defaultDuration = ark ? (is25 ? -1 : 5) : spec.defaultSeconds;
  const duration = request.seconds !== undefined ? request.seconds :
    request.duration !== undefined ? request.duration : defaultDuration;
  if (!(ark && duration === -1) && (!Number.isInteger(duration) || duration < 4 || duration > spec.maxSeconds) ||
      (request.duration !== undefined && duration !== request.duration)) {
    throw new Error("Video duration must be a consistent integer from 4 to " + spec.maxSeconds + " seconds");
  }
  return { content, media, draftID, duration, resolution, videoInput };
}

export function buildSubmitRequest(ctx) {
  const { spec, upstream, family } = mappedModel(ctx);
  const request = ctx.requestBody;
  const { content, media, draftID, duration, resolution, videoInput } = normalizeRequest(request, spec, ctx.config?.videoAssetModels?.[family] === true);
  if (media.length) {
    const separator = videoInput ? "\nreference_video\n" : "\n";
    const marker = utils.sha256(utils.sha256(ctx.apiKey) + separator + media.join("\n"));
    if (!ctx.requestHeaders?.[checkedImages]?.split(",").includes(marker)) {
      throw new Error("The reference media were not verified for this channel");
    }
  }
  const body = { model: upstream, content, resolution };
  if (draftID) {
    const origin = ctx.originTasks?.find((task) => task.taskId === draftID);
    const receipt = origin?.data?.model;
    // A backend may report a concrete official version for a family or
    // deployment ID. Keep explicit official versions distinct across remaps.
    const expected = /^doubao-seedance-/.test(upstream) ? upstream : ctx.model;
    const sameModel = receipt === upstream || receipt === expected ||
      (!/^doubao-seedance-/.test(expected) && modelFamily(receipt) === family);
    const isDraft = origin?.data?.draft ?? (origin?.action === "draft" || origin?.action === "draft_with_video");
    if (!origin || origin.status !== "SUCCESS" || isDraft !== true ||
        !sameModel ||
        typeof origin.upstreamTaskId !== "string" || !/^[A-Za-z0-9_-]{1,96}$/.test(origin.upstreamTaskId)) {
      throw new Error("Use a successful draft belonging to this model and account");
    }
    const id = cgtID.test(origin.data?.volc_task_id) ? origin.data.volc_task_id : origin.upstreamTaskId;
    body.content = [{ type: "draft_task", draft_task: { id } }];
  } else {
    body.duration = duration;
  }
  for (const name of arkOptions) {
    if (draftID && name === "draft" && ctx.baseUrl.replace(/\/+$/, "") === meta.baseUrl) continue;
    if (request[name] !== undefined) body[name] = request[name];
  }
  return {
    url: taskEndpoint(ctx),
    method: "POST",
    headers: { Authorization: "Bearer " + ctx.apiKey, "Content-Type": "application/json" },
    body,
  };
}

export function extractUsage(ctx) {
  if (ctx.usagePurpose === "billing_ratios") {
    throw new Error("This video channel requires token expression pricing");
  }
  const { spec, family } = mappedModel(ctx);
  const request = normalizeRequest(ctx.requestBody, spec, ctx.config?.videoAssetModels?.[family] === true);
  const { duration, resolution, draftID } = request;
  let videoInput = request.videoInput;
  let seconds = duration === -1 ? spec.maxSeconds : duration;
  if (draftID) {
    // A final inherits the completed draft's length. Fall back to the model
    // ceiling when an older snapshot doesn't contain a trustworthy duration.
    const origin = ctx.originTasks?.find((task) => task.taskId === draftID && task.status === "SUCCESS" &&
      (task.data?.draft === true || task.action === "draft" || task.action === "draft_with_video"));
    videoInput = origin?.action === "draft_with_video";
    const inherited = origin?.data?.duration;
    seconds = Number.isInteger(inherited) && inherited >= 4 && inherited <= spec.maxSeconds ? inherited : spec.maxSeconds;
  }
  return { tokens: Math.ceil(spec.pixels[resolution] * (24 * seconds + 1) / 1024), resolution, video_input: videoInput };
}

export function parseSubmitResponse(ctx, response) {
  const id = response.body?.id;
  if (typeof id !== "string" || !/^[A-Za-z0-9_-]{1,96}$/.test(id)) {
    throw new Error("The video service did not return a valid task ID");
  }
  const officialID = response.body?.volc_task_id || id;
  const result = { taskId: id, taskData: cgtID.test(officialID) ? { volc_task_id: officialID } : {} };
  if (ctx.requestBody?.safety_identifier) result.state = { safety_identifier: ctx.requestBody.safety_identifier };
  if (ctx.requestBody?.content?.[0]?.type === "draft_task") {
    result.state = { ...result.state, final_resolution: (ctx.requestBody.resolution ?? "1080p").toLowerCase() };
  }
  return result;
}

export function buildQueryRequest(ctx) {
  return {
    url: taskEndpoint(ctx) + "/" + encodeURIComponent(ctx.taskId),
    method: "GET",
    headers: { Authorization: "Bearer " + ctx.apiKey },
  };
}

export function parseTaskResult(ctx, body) {
  const status = Object.prototype.hasOwnProperty.call(statuses, body?.status) ? statuses[body.status] : "UNKNOWN";
  if (status === "SUCCESS" && ctx.state?.final_resolution &&
      (typeof body.resolution !== "string" || body.resolution.toLowerCase() !== ctx.state.final_resolution || body.draft === true)) {
    return { status: "FAILURE", reason: "The completed video did not match the requested final resolution" };
  }
  return status === "FAILURE" ? { status, reason: "Video generation failed" } : { status };
}

export function extractUsageOnComplete(ctx, result, body) {
  if (body?.status !== "succeeded" || result?.status === "FAILURE") return {};
  const tokens = body.usage?.total_tokens;
  return Number.isSafeInteger(tokens) && tokens > 0 ? { tokens } : {};
}

function resultVideoURL(data) {
  const url = data?.content?.video_url;
  return typeof url === "string" &&
    /^https:\/\/[a-z0-9-]+\.tos-cn-beijing\.volces\.(com|cn)\/[^\s\\]+$/i.test(url) ? url : undefined;
}

export function listArtifacts(task) {
  if (task.status !== "SUCCESS" || !resultVideoURL(task.data)) return [];
  const mimeType = task.data.output_format === "mov" ? "video/quicktime" : "video/mp4";
  return [{ key: "video", type: "video", mimeType }];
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
      const request = normalizeRequest(body, mappedModel(ctx).spec);
      let action = request.media.length ? "reference" : "text_to_video";
      if (body.draft) action = request.videoInput ? "draft_with_video" : "draft";
      if (request.draftID) action = "draft_final";
      const intent = { kind: "submit", model: ctx.model, action, requestBody: body };
      if (request.draftID) intent.originTaskIds = [request.draftID];
      return intent;
    },
    render(ctx, task) {
      if (task.status !== "SUCCESS") return {};
      const url = resultVideoURL(task.data);
      const officialBucket = /^https:\/\/(?:ark-acg-cn-beijing|ark-content-generation(?:-v2)?-cn-beijing)\.tos-cn-beijing\.volces\.com\//i;
      return url && officialBucket.test(url) ? { video_url: url } : {};
    },
  },
};
