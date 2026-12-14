# ModelSpan Seedance 视频 API

下表中的模型均支持火山方舟原生接口和 ModelSpan 通用视频接口。使用方舟 SDK 或 `/api/v3/contents/generations/tasks` 时填写方舟模型 ID，使用 `/v1/videos` 时填写通用模型 ID。

| 模型 | 火山方舟原生模型 ID | ModelSpan 通用模型 ID |
| --- | --- | --- |
| Seedance 2.0 标准版 | `doubao-seedance-2-0-260128` | `seedance-2-0` |
| Seedance 2.0 Fast | `doubao-seedance-2-0-fast-260128` | `seedance-2-0-fast` |
| Seedance 2.0 Mini | `doubao-seedance-2-0-mini-260615` | `seedance-2-0-mini` |
| Seedance 2.5 标准版 | `doubao-seedance-2-5-260628` | `seedance-2-5` |
| Seedance 2.5 Flash | `doubao-seedance-2-5-flash-261115` | `seedance-2-5-flash` |

用当前 API Key 调用 `GET /api/v3/models`，可从 `data[].id` 获取可用的方舟模型 ID。

| 接入协议 | 创建任务 | 返回的任务号 | 完成状态 | 成片地址 |
| --- | --- | --- | --- | --- |
| [火山方舟原生接口](#火山方舟原生接口) | `POST /api/v3/contents/generations/tasks` | `cgt-…` | `succeeded` | `content.video_url` |
| [ModelSpan 通用视频接口](#modelspan-通用视频接口) | `POST /v1/videos` | `task_…` | `completed` | `video_url` |

使用素材 ID 时，方舟原生接口可引用[原生素材库](#火山方舟原生素材库)中的素材，通用接口可引用 [ModelSpan 参考图素材库](#modelspan-参考图素材库)中的图片。

已有视频需要局部修改或续拍时，请使用方舟原生接口和 Seedance 2.5 标准版或 Flash。可直接查看[视频编辑](#视频编辑)和[视频延长](#视频延长)示例。

## 鉴权与模型

在[控制台的 API Key 页面](https://tk12.karsop.cn/keys)创建密钥。视频接口使用 Bearer 鉴权，创建请求使用 JSON。命令行示例使用 Bash、curl 和 jq。先在终端设置下列变量。

```bash
export MODELSPAN_ORIGIN="https://tk12.karsop.cn"
export MODELSPAN_API_KEY="替换为你的完整 API Key"
export REFERENCE_IMAGE_URL="https://cdn.translate.alibaba.com/r/wanx-demo-1.png"
```

| 模型 | 输出分辨率 | 输出时长 | 参考图上限 | 参考音频上限 | 参考视频上限（段数 / 总时长） |
| --- | --- | --- | --- | --- | --- |
| Seedance 2.0 标准版 | `480p`、`720p`、`1080p` | 4–15 秒 | 9 张 | 3 段 | 3 段 / 15 秒 |
| Seedance 2.0 Fast | `480p`、`720p` | 4–15 秒 | 9 张 | 3 段 | 3 段 / 15 秒 |
| Seedance 2.0 Mini | `480p`、`720p` | 4–15 秒 | 9 张 | 3 段 | 3 段 / 15 秒 |
| Seedance 2.5 标准版 | `480p`、`720p`、`1080p`、`4k` | 4–30 秒 | 30 张 | 10 段 | 10 段 / 30 秒 |
| Seedance 2.5 Flash | `480p`、`720p` | 4–30 秒 | 10 张 | 5 段 | 5 段 / 30 秒 |

方舟原生接口支持 `duration: -1`，由模型选择输出时长。五款模型均可接收公网 HTTPS 参考图和参考视频。参考音频和[参考视频](#使用参考视频)请用方舟原生接口提交。Mini 的参考素材请直接传公网 HTTPS 地址。

## 火山方舟原生接口

方舟 SDK 的 `base_url` 为 `https://tk12.karsop.cn/api/v3`，`api_key` 填 ModelSpan API Key。公网素材可直接传 HTTPS 地址，注册素材的用法见[火山方舟原生素材库](#火山方舟原生素材库)。

### 创建任务

`POST /api/v3/contents/generations/tasks`

安装 SDK 后，下面的 Python 示例会提交一笔 480p、4 秒的参考图任务。

```bash
python -m pip install 'volcengine-python-sdk[ark]'
```

```python
import os

from volcenginesdkarkruntime import Ark

client = Ark(
    base_url=os.environ["MODELSPAN_ORIGIN"].rstrip("/") + "/api/v3",
    api_key=os.environ["MODELSPAN_API_KEY"],
)
tasks = client.content_generation.tasks
job = tasks.create(
    model="doubao-seedance-2-0-260128",
    content=[
        {"type": "text", "text": "保留插画主体和构图，镜头缓慢向前移动。"},
        {
            "type": "image_url",
            "image_url": {"url": os.environ["REFERENCE_IMAGE_URL"]},
            "role": "reference_image",
        },
    ],
    resolution="480p",
    duration=4,
    ratio="9:16",
    seed=17,
    generate_audio=False,
    watermark=True,
)
print(job.id)
```

#### 创建请求参数

| 请求字段 | 类型 | 说明 |
| --- | --- | --- |
| `model` | string，必填 | 模型 ID。 |
| `content` | array，必填 | 文本、图像、视频或音频内容。纯文本生成只需一个 `{"type":"text","text":"…"}` 元素，提示词最长 4,000 个字符。基于样片生成正式片时，只传一个 `draft_task` 元素。 |
| `resolution` | string | 普通任务默认 `720p`。2.5 标准版样片使用 `480p`。基于样片生成正式片时必须指定目标分辨率，见下方说明。 |
| `duration` | integer | 普通任务省略时长时，2.0 默认为 5 秒，2.5 自动选择时长。基于样片生成正式片时沿用样片时长，请省略此字段。 |
| `ratio` | string | `adaptive`、`21:9`、`16:9`、`4:3`、`1:1`、`3:4`、`9:16`。 |
| `omni_reference_task_type` | string | 仅 2.5 系列。用 `auto` 自动判断任务类型，`reference` 参考素材生成新视频，`edit` [编辑原视频](#视频编辑)，`extend` [延长视频](#视频延长)。 |
| `seed` | integer | 随机种子，取值 −1 至 2147483647。 |
| `generate_audio`、`watermark` | boolean | 分别控制生成音轨和添加画面水印。 |
| `callback_url` | string | 接收任务状态通知的公网 HTTPS 地址。 |
| `return_last_frame` | boolean | 传 `true` 请求末帧。生成末帧后，查询响应会包含 `content.last_frame_url`。 |
| `draft`、`output_format` | boolean、string | 仅 2.5 标准版支持 480p 样片。2.5 标准版和 Flash 的输出格式可选 `mp4` 或 `mov`。 |
| `execution_expires_after`、`priority` | integer | 分别为任务执行时限（3600–259200 秒）和优先级（0–9）。 |
| `service_tier` | string | `default` 或 `flex`。 |
| `safety_identifier`、`tools` | string、array | 安全标识限 1–64 个可打印 ASCII 字符。工具支持 `[{"type":"web_search"}]`。 |

**参考音频**　使用 `{"type":"audio_url","audio_url":{"url":"…"},"role":"reference_audio"}`。2.0 系列使用音频时需同时提供参考图或参考视频。2.5 标准版和 Flash 可单独使用参考音频。

**基于样片生成正式片（仅 Seedance 2.5 标准版）**

1. 调用 `POST /api/v3/contents/generations/tasks` 创建样片。填写提示词及所需参考素材，设置 `"draft": true` 和 `"resolution": "480p"`。保存返回的 `cgt-…` 任务号，等样片状态变为 `succeeded`。
2. 再次调用同一接口，使用相同的 `model`，将样片任务号填入 `content[0].draft_task.id`，并显式指定目标 `resolution`。以下请求生成 1080p 正式片。

```json
{
  "model": "doubao-seedance-2-5-260628",
  "content": [
    {"type": "draft_task", "draft_task": {"id": "cgt-<样片任务号>"}}
  ],
  "draft": false,
  "resolution": "1080p",
  "return_last_frame": true,
  "watermark": true,
  "output_format": "mp4"
}
```

| 正式片请求字段 | 用法 |
| --- | --- |
| `resolution` | 必填。方舟协议允许 `1080p` 和 `4k`。ModelSpan 已支持直接生成 4K 视频，基于样片生成 4K 正式片尚待线上验证。 |
| `draft` | 省略或设为 `false`。 |
| 提示词、参考素材、`duration`、`ratio`、`generate_audio`、`omni_reference_task_type` | 自动沿用样片。正式片请求中请省略这些字段，重复传入会报错。 |
| `output_format`、`watermark`、`return_last_frame`、`service_tier`、`execution_expires_after`、`priority`、`callback_url`、`safety_identifier` | 按正式片需要重新设置。省略时使用默认值。 |

正式片会返回新的 `cgt-…` 任务号。样片和正式片分别计费，可用各自的任务号查询账单。样片使用了参考视频时，正式片按其目标分辨率使用「含视频输入」单价。[火山方舟样片模式说明](https://docs.volcengine.com/docs/ark/seedance-2-5?lang=zh)

#### 创建成功响应

HTTP 200。响应体只有 `id`。用这个方舟任务号[查询生成结果](#查询任务与下载原片)或[查询账单](#按任务查询账单)。

```json
{"id": "cgt-<任务号>"}
```

### 使用参考视频

调用 `POST /api/v3/contents/generations/tasks`。以下是 Seedance 2.0 标准版生成 4 秒视频的请求体。将示例地址替换为无需登录即可下载的 HTTPS 视频直链，支持 MP4、MOV。

```json
{
  "model": "doubao-seedance-2-0-260128",
  "content": [
    {"type": "text", "text": "参考视频中的镜头运动，生成一段沿海岸线飞行的画面。"},
    {"type": "video_url", "role": "reference_video", "video_url": {"url": "https://cdn.example.com/coast.mp4"}}
  ],
  "resolution": "480p",
  "duration": 4
}
```

2.0 标准版、2.0 Fast、2.5 标准版和 2.5 Flash 也可将 `video_url.url` 换成当前账户已就绪的 `asset://asset-…` 视频素材。Mini 只接收公网 HTTPS 视频直链。每个 `video_url` 元素对应一段视频，段数与总时长见[模型表](#鉴权与模型)。

在 2.5 系列中，同一段视频可以用来参考镜头运动、修改画面或续拍。用请求体顶层的 `omni_reference_task_type` 指定用途。三种模式下，视频在 `content` 中的 `role` 都是 `reference_video`。

| 目标 | 模式 | `ratio` | `duration` |
| --- | --- | --- | --- |
| 借用原片的运镜或风格，生成新画面 | `reference` | 可指定比例 | 4–30 秒或 `-1` |
| [修改原片中的画面或声音](#视频编辑) | `edit` | 必填 `adaptive` | 必填 `-1` |
| [在原片开头或结尾续拍](#视频延长) | `extend` | 必填 `adaptive` | 4–30 秒或 `-1` |

### 视频编辑

用 Seedance 2.5 标准版或 Flash 修改原视频中的指定内容。待编辑视频须为 **4–30 秒**。显式传入 `ratio: "adaptive"` 和 `duration: -1`，输出沿用原片宽高比，时长与原片基本一致。即使原片为 6 秒，也应传 `-1`。

下面的示例把行驶中的白色汽车改为深蓝色。提示词用 `@video1` 指向第一段视频，同时说明要修改的部位和要保留的细节。模型会重新生成画面，未指定的细节也可能变化。

先按[鉴权与模型](#鉴权与模型)设置环境变量。在 Bash 中执行以下命令，按提示输入 MP4 或 MOV 的公网 HTTPS 直链，或当前账号下已就绪的[原生视频素材](#在视频任务中引用素材)地址（`asset://asset-…`）。

```bash
read -r -p '待编辑视频地址：' VIDEO_URL &&
EDIT_ID=$(curl --fail-with-body -sS "$MODELSPAN_ORIGIN/api/v3/contents/generations/tasks" \
  -H "Authorization: Bearer $MODELSPAN_API_KEY" \
  -H 'Content-Type: application/json' \
  -d "$(jq -n --arg video "$VIDEO_URL" '{
    model: "doubao-seedance-2-5-260628",
    content: [
      {type: "text", text: "把 @video1 中白色汽车的车身改成深蓝色。保留车窗反光、车轮、行驶轨迹、背景和镜头运动。"},
      {type: "video_url", role: "reference_video", video_url: {url: $video}}
    ],
    omni_reference_task_type: "edit",
    ratio: "adaptive",
    duration: -1,
    resolution: "720p"
  }')" | jq -er '.id // error(.error.message // "未返回任务号")') &&
echo "$EDIT_ID"
```

**配合图片替换物体**　如需按实物照片更换杯子，将以下对象追加到 `content` 数组，用实际图片地址替换示例地址。把原提示词改为「将 @video1 中桌上的杯子替换成 @image1 中的白瓷杯，保留杯子的位置、手指动作和桌面阴影」。图片的角色填 `reference_image`，不能与首帧或尾帧模式混用。

```json
{"type": "image_url", "role": "reference_image", "image_url": {"url": "https://cdn.example.com/cup.png"}}
```

提交成功后，`EDIT_ID` 保存返回的 `cgt-…` 任务号。在同一终端执行 `ARK_ID="$EDIT_ID"`，再[查询任务与下载原片](#查询任务与下载原片)。

### 视频延长

从原片结尾继续拍摄，或补出开头之前的画面。用 `omni_reference_task_type: "extend"`，并显式传入 `ratio: "adaptive"`。在提示词里写明「向后延长」或「向前延长」，再说明衔接处的主体动作、运动方向和镜头位置。

下面用 Seedance 2.5 Flash 续拍一段骑行视频。原片结尾，骑行者正沿海岸公路驶向弯道。请求将输出时长设为 8 秒。也可传 4–30 之间的其他整数，或传 `-1` 让模型选择时长。实际成片时长以查询响应的 `duration` 为准。

先按[鉴权与模型](#鉴权与模型)设置环境变量。运行命令后输入原视频的公网 HTTPS 直链或已就绪的 `asset://asset-…` 视频地址。

```bash
read -r -p '待延长视频地址：' VIDEO_URL &&
EXTEND_ID=$(curl --fail-with-body -sS "$MODELSPAN_ORIGIN/api/v3/contents/generations/tasks" \
  -H "Authorization: Bearer $MODELSPAN_API_KEY" \
  -H 'Content-Type: application/json' \
  -d "$(jq -n --arg video "$VIDEO_URL" '{
    model: "doubao-seedance-2-5-flash-261115",
    content: [
      {type: "text", text: "向后延长 @video1。骑行者保持原来的速度向右过弯，镜头继续从后方跟拍，弯道尽头逐渐露出一座白色灯塔。保持黄昏的光线，不切镜。"},
      {type: "video_url", role: "reference_video", video_url: {url: $video}}
    ],
    omni_reference_task_type: "extend",
    ratio: "adaptive",
    duration: 8,
    resolution: "720p"
  }')" | jq -er '.id // error(.error.message // "未返回任务号")') &&
echo "$EXTEND_ID"
```

**向前延长**　保留上述参数，把提示词改为「向前延长 @video1。骑行者从路边起步，逐渐加速进入海岸公路。镜头移到骑行者身后，衔接原片开头的构图和速度」。无需增加方向字段。

提交成功后，在同一终端执行 `ARK_ID="$EXTEND_ID"`，再[查询任务与下载原片](#查询任务与下载原片)。状态为 `succeeded` 时，`content.video_url` 是本次生成结果的下载地址。

#### 编辑和延长常见问题

| 现象 | 排查方法 |
| --- | --- |
| 提交时提示参数无效 | 确认使用 `POST /api/v3/contents/generations/tasks`、2.5 系列方舟模型 ID 和 `reference_video`。两种模式都要传 `ratio: "adaptive"`，编辑时还要传数字 `-1`。 |
| 任务已创建，随后失败 | 用任务号查询 `error.code` 和 `error.message`。确认直链未过期，或素材状态为 `Active`、类型为 `Video`。检查编辑原片时长和[参考视频总时长上限](#鉴权与模型)。 |
| 编辑短片时预扣额度较高 | 两种模式都按[含视频输入](#参考视频计费)计费。2.5 系列传 `duration: -1` 时按 30 秒估算输出用量，完成后按实际用量结算。可用各自的任务号[查询账单](#按任务查询账单)。 |

### 用两张图指定首尾帧

准备两张可通过公网 HTTPS 访问的图片。第一张指定开场画面，第二张指定结束画面。复制命令后，按提示粘贴两个地址。

```bash
read -r -p '首帧图片 URL：' FIRST_FRAME_URL
read -r -p '尾帧图片 URL：' LAST_FRAME_URL
ARK_ID=$(curl --fail-with-body -sS "$MODELSPAN_ORIGIN/api/v3/contents/generations/tasks" \
  -H "Authorization: Bearer $MODELSPAN_API_KEY" -H 'Content-Type: application/json' \
  -d "$(jq -n --arg first "$FIRST_FRAME_URL" --arg last "$LAST_FRAME_URL" '{
    model: "doubao-seedance-2-5-260628",
    content: [
      {type: "text", text: "从开场画面平滑过渡到结束画面，保持镜头稳定。"},
      {type: "image_url", role: "first_frame", image_url: {url: $first}},
      {type: "image_url", role: "last_frame", image_url: {url: $last}}
    ],
    resolution: "720p", duration: 4, ratio: "adaptive"
  }')" | jq -er '.id // empty') && echo "$ARK_ID"
```

只指定开头时，保留 `first_frame`，删去 `last_frame`。2.5 的首尾帧任务使用 `adaptive` 比例，也可省略 `ratio`。同一任务中，首尾帧不能与其他参考图、参考视频或参考音频混用。

### 查询任务与下载原片

`GET /api/v3/contents/generations/tasks/{id}`

用 curl 创建任务并保存 `ARK_ID` 后，可在同一终端查询进度。状态为 `succeeded` 时，读取 `content.video_url`。

```bash
curl --fail-with-body -sS "$MODELSPAN_ORIGIN/api/v3/contents/generations/tasks/$ARK_ID" \
  -H "Authorization: Bearer $MODELSPAN_API_KEY" | jq .
```

#### 查询成功响应

以下是 Seedance 2.0 标准版一笔 480p、4 秒参考图任务的完整查询回包。任务号和签名地址已脱敏。

```json
{
  "id": "cgt-<任务号>",
  "model": "doubao-seedance-2-0-260128",
  "status": "succeeded",
  "created_at": 1796641593,
  "updated_at": 1796641811,
  "content": {
    "video_url": "https://ark-acg-cn-beijing.tos-cn-beijing.volces.com/<对象路径>?<签名参数>"
  },
  "resolution": "480p",
  "duration": 4,
  "ratio": "9:16",
  "framespersecond": 24,
  "seed": 17,
  "generate_audio": false,
  "draft": false,
  "output_format": "mp4",
  "execution_expires_after": 172800,
  "priority": 0,
  "service_tier": "default",
  "usage": {
    "completion_tokens": 40594,
    "total_tokens": 40594
  }
}
```

| 返回条件 | 查询响应字段 |
| --- | --- |
| 每次查询成功 | `id`、`model`、`status`、`created_at`、`updated_at`。时间戳单位为秒。 |
| `status` 为 `succeeded` | `content.video_url`、`resolution`、`duration`、`usage.completion_tokens`、`usage.total_tokens`。在签名到期前对完整的 `video_url` 发起 GET 即可下载，无需 API Key。 |
| 任务结果含有对应参数 | `ratio`、`seed`、`generate_audio`、`draft`、`output_format`、`framespersecond`、`execution_expires_after`、`priority`、`service_tier`。 |
| 任务产生末帧或关联样片 | 有有效末帧地址时返回 `content.last_frame_url`。结果中有有效的方舟样片任务号时返回 `draft_task_id`。 |
| 任务结果包含网页搜索或安全标识 | 网页搜索工具可返回 `tools`，成功结果有工具用量时可返回 `usage.tool_usage.web_search`。`safety_identifier` 仅在与请求中的值一致时返回。 |
| `status` 为 `failed` 或 `expired` | `error.code` 和 `error.message`。 |

`watermark`、`callback_url` 和 `return_last_frame` 只在创建时传入。请求中的 `content` 是提示词和参考素材的数组，成功回包中的 `content` 是包含成片地址的对象。

#### SDK 轮询

`queued` 表示排队，`running` 表示生成中。使用前文的 Python SDK 创建任务时，可用下列代码轮询 `job.id`。

```python
import time

deadline = time.monotonic() + 1800
while time.monotonic() < deadline:
    result = tasks.get(task_id=job.id)
    if result.status == "succeeded":
        print(result.content.video_url)
        print(result.resolution, result.duration, result.usage.total_tokens)
        break
    if result.status in {"failed", "expired", "cancelled"}:
        raise RuntimeError(f"{job.id}: {result.status} {result.error}")
    time.sleep(10)
else:
    raise TimeoutError(f"稍后用任务号 {job.id} 继续查询")
```

### 列表、取消与回调

| 操作 | 调用方式 | 结果 |
| --- | --- | --- |
| 列出任务 | `GET /api/v3/contents/generations/tasks` | 返回 `items`、`total`。查询最近 7 天创建的方舟任务。默认 `page_num=1`、`page_size=20`，每页最多 500 条。 |
| 筛选列表 | 在列表请求中传 `filter.model`、`filter.status`、`filter.service_tier` 或 `filter.task_ids` | 多个任务号可重复传 `filter.task_ids`。 |
| 取消或删除 | `DELETE /api/v3/contents/generations/tasks/{id}` | 排队中的任务可申请取消，执行中的任务返回 HTTP 409。已结束的任务可删除其查询记录。 |

创建请求可选传 `callback_url`。ModelSpan 向该地址发送 JSON 格式的 POST，字段与单笔任务查询一致。接收端按 `id` 和 `status` 去重，处理成功后返回 HTTP 2xx。

### 失败与重试

HTTP 错误正文包含 `error.code` 和 `error.message`。例如，查询 7 天范围以外的任务号会返回 HTTP 404，错误码为 `NotFound`。

创建任务时可附带 `Idempotency-Key` 请求头（1–128 个无空格的可打印 ASCII 字符）。遇到连接超时，使用原键和原请求体重试。相同键对应不同请求体时返回 HTTP 409。未使用幂等键且未收到任务号时，先查询任务列表，避免重复创建。

已取得任务号但生成失败时，可[按任务号核对扣费和退款](#失败任务如何核对扣费)。

## ModelSpan 通用视频接口

从 `POST /v1/videos` 创建任务，保存返回的 `task_…` 编号。查询成功后，成片地址在响应顶层的 `video_url`。以下命令在 Bash 中运行。

### 查询可用模型

`GET /v1/models` 返回当前密钥可调用的模型。创建任务时填写文首表格中的 ModelSpan 通用模型 ID。

```bash
curl --fail-with-body -sS "$MODELSPAN_ORIGIN/v1/models" \
  -H "Authorization: Bearer $MODELSPAN_API_KEY" | jq -r '.data[].id'
```

### 创建视频任务

`POST /v1/videos` 接收 JSON。下例用一张公网参考图生成 4 秒、480p 的视频。从创建响应中取出 `id`，保存为 `VIDEO_ID`。

```bash
curl --fail-with-body -sS "$MODELSPAN_ORIGIN/v1/videos" \
  -H "Authorization: Bearer $MODELSPAN_API_KEY" \
  -H "Content-Type: application/json" \
  -d "$(jq -n --arg image "$REFERENCE_IMAGE_URL" '{
    "model": "seedance-2-0",
    "prompt": "保留插画中的主体和配色，镜头缓慢向前推进。",
    "seconds": 4,
    "resolution": "480p",
    "image_urls": [$image]
  }')" -o video-created.json
VIDEO_ID=$(jq -er '.id' video-created.json)
```

创建响应节选（HTTP 200）

```json
{
  "id": "task_EXAMPLE",
  "object": "video",
  "status": "queued",
  "progress": 0
}
```

| 请求字段 | 类型 | 说明 |
| --- | --- | --- |
| `model` | string，必填 | 当前密钥可用的模型 ID。 |
| `prompt` | string，必填 | 非空提示词，最多 4000 个字符。 |
| `image_urls` | string[] | 每项填写公网 HTTPS 图片地址，纯文本生成时省略。除 Mini 外，也可使用已就绪且与该模型兼容的 ModelSpan 素材 URI。每单图片数量见[模型规格表](#鉴权与模型)。图片顺序不指定首尾帧。指定开头和结尾请用[方舟首尾帧示例](#用两张图指定首尾帧)。 |
| `seconds` | integer | 2.0 支持 4–15 秒，默认 4 秒。2.5 支持 4–30 秒，默认 5 秒。`duration` 与 `seconds` 同义，同时传入时取值须相等。 |
| `resolution` | string | 默认 `480p`。Fast、Mini 和 Flash 最高支持 `720p`，标准版的可选值见[模型规格表](#鉴权与模型)。 |
| `ratio` | string | `adaptive`、`21:9`、`16:9`、`4:3`、`1:1`、`3:4`、`9:16`。 |
| `seed` | integer | 随机种子，取值范围 −1 至 2147483647。 |
| `generate_audio`、`watermark` | boolean | 分别控制是否生成音轨、是否添加水印。 |
| `callback_url` | string | 接收任务状态通知的公网 HTTPS 地址。回调使用本接口的 `task_…` 编号。 |
| `draft` | boolean | 仅 2.5 标准版可传 `true` 创建 480p 样片。 |
| `n` | integer | 单次请求生成一个视频。可省略，传入时取 `1`。 |

### 查询任务与下载成片

`GET /v1/videos/{id}` 返回当前状态。以下脚本沿用创建时取得的 `VIDEO_ID`，每 10 秒查询一次，最多查询 120 次。

```bash
for ((i=0; i<120; i++)); do
  curl --fail-with-body -sS --max-time 30 "$MODELSPAN_ORIGIN/v1/videos/$VIDEO_ID" \
    -H "Authorization: Bearer $MODELSPAN_API_KEY" -o video-status.json || break
  case $(jq -r '.status' video-status.json) in
    completed) jq -r '.video_url' video-status.json; break ;;
    failed)    jq . video-status.json >&2; break ;;
    queued|in_progress|unknown) sleep 10 ;;
    *)         jq . video-status.json >&2; break ;;
  esac
done
```

完成响应节选（任务号、对象路径和签名已脱敏）

```json
{
  "id": "task_EXAMPLE",
  "object": "video",
  "status": "completed",
  "progress": 100,
  "video_url": "https://ark-acg-cn-beijing.tos-cn-beijing.volces.com/OBJECT_KEY.mp4?SIGNED_QUERY"
}
```

`progress` 为整数百分比。创建时间 `created_at` 和完成时间 `completed_at` 均为 Unix 秒。收到 `completed` 后，对 `video_url` 的完整签名地址发起 GET 即可下载火山原片。下载请求无需 API Key。也可用同一账户的密钥从 ModelSpan 下载。

```bash
curl --fail -sS "$MODELSPAN_ORIGIN/v1/videos/$VIDEO_ID/content" \
  -H "Authorization: Bearer $MODELSPAN_API_KEY" -o video.mp4
```

`HEAD /v1/videos/{id}/content` 可查看媒体响应头。支持范围下载时，带 `Range` 的请求返回 HTTP 206。

### 错误处理

查询未知任务或其他账户的任务时，服务返回 HTTP 400。

```json
{"code":"task_not_exist","message":"task_not_exist","data":null}
```

核对任务号是否来自本接口，以及密钥所属账户。创建请求返回 400 时查看 `error.message` 并核对请求字段。任务返回 `failed` 时停止轮询，按[失败单对账说明](#失败任务如何核对扣费)确认实扣。提交连接超时且未收到任务号时，先核对使用日志，再决定是否重提。重复提交可能产生第二笔订单。

## 火山方舟原生素材库

素材管理使用 `POST https://tk12.karsop.cn/?Action={Action}&Version=2024-01-01`。创建、查询、列举、更新和删除均使用 POST，参数放在 JSON 请求体中，字段名区分大小写。可直接用 ModelSpan API Key 调用，也可使用[火山 OpenAPI SDK 签名](#使用火山-openapi-sdk)。

### 创建素材组并注册图片

在同一个 Bash 终端运行以下示例。沿用[鉴权与模型](#鉴权与模型)中的三个环境变量，将 `REFERENCE_IMAGE_URL` 设为服务可读取的公网 HTTPS 图片地址。带签名的图片地址须在入库期间保持有效。

```bash
set -o pipefail
asset_action() {
  curl --fail-with-body -sS --max-time 30 \
    "$MODELSPAN_ORIGIN/?Action=$1&Version=2024-01-01" \
    -H "Authorization: Bearer $MODELSPAN_API_KEY" \
    -H 'Content-Type: application/json' --data "$2"
}

ARK_GROUP_ID=$(asset_action CreateAssetGroup '{"Name":"产品参考图","GroupType":"AIGC"}' \
  | jq -er '.Result.Id // empty') &&
ARK_ASSET_ID=$(asset_action CreateAsset "$(jq -n \
  --arg group "$ARK_GROUP_ID" --arg url "$REFERENCE_IMAGE_URL" \
  '{GroupId:$group, AssetType:"Image", URL:$url, Name:"产品正面"}')" \
  | jq -er '.Result.Id // empty') &&
export ARK_ASSET_ID && echo "$ARK_ASSET_ID"
```

两次创建成功均返回 HTTP 200。组号在 `Result.Id`（`group-…`），注册图片返回的 `Result.Id` 是素材号（`asset-…`）。图片入库是异步的。用 `GetAsset` 查到 `Active` 后即可引用。

```bash
asset_action GetAsset "$(jq -n --arg id "$ARK_ASSET_ID" '{Id:$id}')" \
  | jq '.Result | {Id, GroupId, AssetType, Status, Error}'
```

| `Result.Status` | 处理方式 |
| --- | --- |
| `Processing` | 等待几秒后用同一个素材号再次查询。 |
| `Active` | 素材已就绪，可在支持素材 ID 的模型中使用 `asset://` 加完整素材号。 |
| `Failed` | 读取 `Result.Error.Code` 和 `Result.Error.Message` 获取失败原因。 |

HTTP 请求出错时，错误码和说明位于 `ResponseMetadata.Error.Code` 和 `ResponseMetadata.Error.Message`。排查时保留 `ResponseMetadata.RequestId`。[火山方舟 GetAsset 字段说明](https://docs.volcengine.com/docs/ark/get-asset-api?lang=zh)

### 在视频任务中引用素材

注册参考视频时，调用同一个 `CreateAsset`，将 `AssetType` 设为 `Video`，`URL` 填原视频的公网 HTTPS 直链。下面的请求体可配合上文的 `asset_action` 使用。请替换组号和文件地址。

```json
{"GroupId":"group-<素材组号>","AssetType":"Video","URL":"https://cdn.example.com/coast.mp4","Name":"海岸航拍"}
```

用返回的 `Result.Id` 查询 `GetAsset`。当 `Result.Status` 为 `Active` 且 `Result.AssetType` 为 `Video` 时，将 `asset://` 加完整素材号填入[参考视频请求](#使用参考视频)的 `content[].video_url.url`。

以下示例使用同一账户已就绪的图片，提交一笔 Seedance 2.0 标准版、480p、4 秒视频任务。把完整素材号拼成 `asset://asset-…`，填入 `content[].image_url.url`，并将 `role` 设为 `reference_image`。Seedance 2.0 Mini 请使用公网 HTTPS 图片地址。

```bash
ARK_ID=$(curl --fail-with-body -sS "$MODELSPAN_ORIGIN/api/v3/contents/generations/tasks" \
  -H "Authorization: Bearer $MODELSPAN_API_KEY" -H 'Content-Type: application/json' \
  -d "$(jq -n --arg id "$ARK_ASSET_ID" '{
    model: "doubao-seedance-2-0-260128", resolution: "480p", duration: 4,
    content: [
      {type: "text", text: "保持产品外观，镜头缓慢推进。"},
      {type: "image_url", role: "reference_image", image_url: {url: ("asset://" + $id)}}
    ]
  }')" | jq -er '.id // empty') && echo "$ARK_ID"
```

创建成功后，使用返回的 `cgt-…` 任务号[查询进度和火山原片地址](#查询任务与下载原片)。

### 使用火山 OpenAPI SDK

使用官方 Python 包 `volcengine-python-sdk`。签名服务名为 `ark`，区域为 `cn-beijing`，Host 为 `tk12.karsop.cn`。先用 ModelSpan API Key 调用 `POST /v1/seedance/assets/credentials` 取得签名用的 `AccessKeyId` 和 `SecretAccessKey`。下面的示例在服务端取得凭证，查询前文导出的 `ARK_ASSET_ID`。

```python
import json
import os
from urllib.request import Request, urlopen

from volcenginesdkcore import ApiClient, Configuration
from volcenginesdkcore.universal import UniversalApi, UniversalInfo

request = Request(
    "https://tk12.karsop.cn/v1/seedance/assets/credentials",
    data=b"{}",
    headers={"Authorization": "Bearer " + os.environ["MODELSPAN_API_KEY"],
             "Content-Type": "application/json"},
)
with urlopen(request, timeout=30) as response:
    pair = json.load(response)

config = Configuration()
config.host, config.scheme, config.region = "tk12.karsop.cn", "https", "cn-beijing"
config.ak, config.sk = pair["AccessKeyId"], pair["SecretAccessKey"]
api = UniversalApi(ApiClient(config))
action = UniversalInfo(method="POST", service="ark", version="2024-01-01",
                       action="GetAsset", content_type="application/json")
asset = api.do_call(action, {"Id": os.environ["ARK_ASSET_ID"]}, _request_timeout=30)
print(asset["Id"], asset["Status"])
```

### 素材管理操作

| 操作 | 素材组 Action | 素材 Action |
| --- | --- | --- |
| 创建 | `CreateAssetGroup` | `CreateAsset` |
| 按 ID 查询 | `GetAssetGroup` | `GetAsset` |
| 列表 | `ListAssetGroups` | `ListAssets` |
| 更新 | `UpdateAssetGroup` | `UpdateAsset` |
| 删除 | `DeleteAssetGroup` | `DeleteAsset` |

查询、更新、删除单项时传 `Id`。组可更新 `Name` 和 `Description`，素材可更新 `Name`。列表请求使用 `Filter` 对象，结果在 `Result.Items`。

- 列出素材组：`{"Filter":{"GroupType":"AIGC"},"PageNumber":1,"PageSize":20}`。
- 列出组内素材：`{"Filter":{"GroupIds":["group-…"]},"PageNumber":1,"PageSize":20}`，将 `group-…` 替换为实际组号。

素材按账户和项目隔离。省略 `ProjectName` 时使用 `default`。如在创建时指定了项目，后续管理请求也须传入相同的 `ProjectName`。

## ModelSpan 参考图素材库

单次使用的参考图可以直接传公网 HTTPS 地址。需要反复使用同一张图时，可将图片注册到 ModelSpan 素材组。注册成功后得到一个图片 ID。图片处理完成后，用 `data.uri` 引用它。

### 建组、注册和查询

示例使用前文的 `REFERENCE_IMAGE_URL`。如果图片地址带有签名，请确保签名在处理期间有效。

```bash
ASSETS="$MODELSPAN_ORIGIN/v1/seedance/assets"
AUTH="Authorization: Bearer $MODELSPAN_API_KEY"

# 创建素材组，保存组 ID
GROUP_ID=$(curl -fsS "$ASSETS/groups" \
  -H "$AUTH" -H 'Content-Type: application/json' \
  -H 'Idempotency-Key: lookbook-group-001' \
  -d '{"name":"产品参考图"}' | jq -er '.data.id')

# 注册图片，保存图片 ID
ASSET_ID=$(curl -fsS "$ASSETS/groups/$GROUP_ID/assets" \
  -H "$AUTH" -H 'Content-Type: application/json' \
  -H 'Idempotency-Key: lookbook-image-001' \
  -d "$(jq -n --arg url "$REFERENCE_IMAGE_URL" '{url:$url, name:"产品正面"}')" \
  | jq -er '.data.id')

# 刷新处理状态
curl -fsS -H "$AUTH" "$ASSETS/items/$ASSET_ID" | jq '.data | {id, status, uri}'
```

建组和注册成功时返回 HTTP 201。示例中的两个 `Idempotency-Key` 分别标识一次建组和一次注册。重试同一操作时保留原键和请求体。创建新的组或图片时换一个键。

| `data.status` | 处理方式 |
| --- | --- |
| `processing` | 图片仍在处理，稍后再次查询图片 ID。 |
| `active` | 复制 `data.uri`（格式为 `asset://<图片 UUID>`），填入 ModelSpan 通用视频接口的 `image_urls` 数组。该字段也接受公网 HTTPS 图片地址。 |
| `failed` | 检查源文件及其访问权限，修正后重新注册。 |

素材按账户归属。其他账户查询该素材会收到 HTTP 404。同一视频需要多张已注册图片时，放在同一个素材组可确保素材归属一致。跨组引用若返回 HTTP 400（`incompatible_asset_accounts`），把要搭配的图片注册到同一组后重试。HTTP 409（`asset_not_ready`）表示引用的图片尚未就绪。

### 素材接口

下表的路径均以 `/v1/seedance/assets` 为前缀。

| 方法 | 路径 | 参数或结果 |
| --- | --- | --- |
| POST | `/groups` | 必填 `name`（1–64 字符），可选 `description`（最多 512 字符）。 |
| GET | `/groups` | 分页列出当前账户的素材组。 |
| GET | `/groups/{group_id}` | 返回组详情，`data.asset_count` 为组内图片数。 |
| POST | `/groups/{group_id}/assets` | 必填 `url`，可选 `name`（1–64 字符）和 `media_type`（仅支持 `Image`）。 |
| GET | `/groups/{group_id}/assets` | 分页列出组内图片，包含最近一次查询到的状态。 |
| GET | `/items/{asset_id}` | 刷新单张图片的处理状态，读取 `data.status` 和 `data.uri`。 |

两个列表都接受 `page`（从 1 起）和 `page_size`（默认 20，范围 1–100）。分页结果在 `data.items`，总数在 `data.total`。

## 额度与视频账单

### 参考视频计费

含参考视频的任务按火山方舟在线推理原价结算。下表单位为人民币元 / 百万 token，按模型和**输出分辨率**选择单价。公网视频与素材库视频使用同一单价。

| 模型 | 480p / 720p | 1080p | 4K |
| --- | --- | --- | --- |
| Seedance 2.0 标准版 | 28 | 31 | — |
| Seedance 2.0 Fast | 22 | — | — |
| Seedance 2.0 Mini | 14 | — | — |
| Seedance 2.5 标准版 | 42 | 46 | 19 |
| Seedance 2.5 Flash | 28 | — | — |

提交时按预计输出用量和对应单价预扣额度。完成后按实际总用量结算，其中包括输入视频的用量。例如，2.0 标准版生成 720p 视频，若回执为 100,000 token，按 28 元 / 百万 token 结算为 2.80 元。仅使用文本、图片或音频时适用「不含视频输入」单价。[火山方舟模型价格](https://docs.volcengine.com/docs/ark/model-pricing?lang=zh)

### 查询密钥额度

```bash
curl -fsS "$MODELSPAN_ORIGIN/api/usage/token/" \
  -H "Authorization: Bearer $MODELSPAN_API_KEY"
```

| 响应字段 | 含义 |
| --- | --- |
| `data.total_granted`、`data.total_used`、`data.total_available` | 当前密钥的总额度、已用额度和剩余额度，单位为平台额度。 |
| `data.unlimited_quota` | 为 `true` 时，密钥本身不设额度上限，调用仍受账户余额限制。 |
| `data.expires_at` | 密钥到期时间，Unix 秒。`0` 表示长期有效。 |
| `data.model_limits_enabled`、`data.model_limits` | 是否启用了密钥模型限制，以及所配置的模型清单。 |
| `data.user_quota` | 密钥开启「允许查询用户额度」后返回，包含账户的 `total_available` 和 `total_used`。 |

### 按任务查询账单

使用提交任务的同一把 API Key 查询。两种视频接口共用此账单接口，`TASK_ID` 填创建响应的 `id`，保留 `cgt-` 或 `task_` 前缀。查询前，在终端设置 `TASK_ID`。

```bash
TASK_ID="替换为创建响应中的完整 id"
curl -fsS "$MODELSPAN_ORIGIN/v1/billing/usage/$TASK_ID" \
  -H "Authorization: Bearer $MODELSPAN_API_KEY"
```

HTTP 200 响应示例（金额为演示值）

```json
{
  "data": {
    "task_id": "task_example",
    "model": "seedance-2-0",
    "task_status": "completed",
    "billing_status": "settled",
    "created_at": 1796083210,
    "completed_at": 1796083324,
    "currency": "USD",
    "precharged_quota": 110000,
    "charged_quota": 100000,
    "refunded_quota": 10000,
    "precharged_usd": "0.22",
    "charged_usd": "0.2",
    "refunded_usd": "0.02"
  }
}
```

状态为 `settled` 时，按 `charged_usd` 对账。该字段已扣除退款。`precharged_usd` 是提交时预扣的金额，`refunded_usd` 是已退金额。`*_usd` 为十进制字符串，`*_quota` 为整数额度。金额为 `null` 表示暂无可核实的数值。

### 失败任务如何核对扣费

如果创建时因参数或鉴权错误被拒，响应中没有任务号，先按错误信息修正请求。如果是连接超时且未收到任务号，受理结果仍不确定。先用原密钥按提交时间[查账单](#分页查询账单)，或到[使用日志](https://tk12.karsop.cn/usage-logs)核对。

已经拿到任务号时，用提交任务的同一把 API Key 查询。下列命令显示这笔任务的结算状态、净扣费和退款。

```bash
read -r -p '任务号（cgt-… 或 task_…）：' TASK_ID
curl --fail-with-body -sS "$MODELSPAN_ORIGIN/v1/billing/usage/$TASK_ID" \
  -H "Authorization: Bearer $MODELSPAN_API_KEY" \
  | jq -e 'if .error then error(.error.message) else .data |
      {task_status, billing_status, charged_usd, charged_quota, refunded_usd, refunded_quota} end'
```

| `billing_status` | 如何对账 |
| --- | --- |
| `refunded` | 已全额退款，净扣费 `charged_quota` 为 `0`。 |
| `refund_pending` | 退款尚待确认，稍后用同一任务号再查。`null` 表示金额待确认。 |
| `settled` | 已结算，读取 `charged_usd`。如果美元字段为 `null`，可用 `charged_quota` 核对平台额度。 |
| `pending` | 等待结算，稍后再查。 |
| `unknown` | 现有记录不足以确认扣费或退款，保留任务号供核对。 |

查询返回 HTTP 404（`billing_not_found`）时，核对任务号和 API Key。换用同一账户下的另一把密钥也可能返回 404，仅凭这个响应无法判断是否扣过款。

### 分页查询账单

```bash
curl -fsS --get "$MODELSPAN_ORIGIN/v1/billing/usage" \
  -H "Authorization: Bearer $MODELSPAN_API_KEY" \
  --data-urlencode 'model=doubao-seedance-2-0-260128' \
  --data-urlencode 'page=1' --data-urlencode 'page_size=20'
```

按 `model` 或任务创建时间筛选。`start_time` 含起始秒，`end_time` 不含结束秒，均使用 Unix 秒。结果按创建时间倒序排列，`data.items` 为当前页账单，`data.total` 为匹配总数。`page` 从 1 起，`page_size` 默认 20，范围 1–100。

HTTP 400 和 `error.code=invalid_billing_query` 表示筛选参数无效。单笔查询返回 HTTP 404 和 `error.code=billing_not_found` 时，核对任务 ID 和提交时的 API Key。

[模型价格](https://tk12.karsop.cn/pricing) · [使用日志](https://tk12.karsop.cn/usage-logs)
