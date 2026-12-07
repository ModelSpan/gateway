# ModelSpan Seedance 视频 API

**Seedance 2.0 标准版和 Seedance 2.5 标准版均支持火山方舟原生视频协议。** 两款也支持 New API。创建视频时，按所用协议复制对应的模型 ID。

| 模型 | 火山方舟原生模型 ID | New API 模型 ID |
| --- | --- | --- |
| Seedance 2.0 标准版 | `doubao-seedance-2-0-260128` | `seedance-2-0` |
| Seedance 2.5 标准版 | `doubao-seedance-2-5-260628` | `seedance-2-5` |

**确认你的 Key 能用哪款**　用自己的 ModelSpan API Key 调用 `GET /api/v3/models`。返回的 `data[].id` 就是这把 Key 可以填写的方舟模型 ID。[查看查询命令](#模型)

Seedance 2.0 Fast、2.0 Mini 和 2.5 Flash 暂未开放。

| 接入协议 | 创建任务 | 返回的任务号 | 完成状态 | 成片地址 |
| --- | --- | --- | --- | --- |
| [火山方舟原生协议](#火山方舟原生协议) | `POST /api/v3/contents/generations/tasks` | `cgt-…` | `succeeded` | `content.video_url` |
| [New API 默认视频接口](#new-api-默认视频接口) | `POST /v1/videos` | `task_…` | `completed` | `video_url` |

常用示例　[方舟 4K](#用方舟生成-4k-视频) · [New API 4K](#用-new-api-生成-4k-视频) · [指定首尾帧](#用两张图指定首尾帧) · [失败单查扣费](#失败任务如何核对扣费)

## 鉴权与模型

在[控制台的 API Key 页面](https://tk12.karsop.cn/keys)创建密钥。所有示例使用 Bearer 鉴权，创建请求使用 JSON。命令行示例使用 Bash、curl 和 jq。先在终端设置下列变量。

```bash
export MODELSPAN_ORIGIN="https://tk12.karsop.cn"
export MODELSPAN_API_KEY="替换为你的完整 API Key"
export REFERENCE_IMAGE_URL="https://cdn.translate.alibaba.com/r/wanx-demo-1.png"
```

| 模型 | 输出分辨率 | 指定时长 |
| --- | --- | --- |
| Seedance 2.0 标准版 | `480p`、`720p`、`1080p` | 4–15 秒 |
| Seedance 2.5 标准版 | `480p`、`720p`、`1080p`、`4k` | 4–30 秒 |

4K 请求使用小写 `"4k"`。方舟原生协议另支持 `duration: -1`，由模型选择时长。当前支持公网参考图，参考视频输入暂未开放。

## 火山方舟原生协议

方舟 SDK 的 `base_url` 为 `https://tk12.karsop.cn/api/v3`，`api_key` 填 ModelSpan API Key。视频创建、查询和公网参考图可按本节接入。方舟原生私有素材库（`CreateAsset`、`asset-…`）暂未开放。

### 模型

用提交视频时的同一把 Key 查询方舟原生视频模型。模型列表会随所属分组和密钥的模型权限变化。New API 的 `GET /v1/models` 用于查询其通用模型列表。

```bash
curl --fail-with-body -sS "$MODELSPAN_ORIGIN/api/v3/models" \
  -H "Authorization: Bearer $MODELSPAN_API_KEY" | jq -r 'if .error then error(.error.message) else [.data[].id] end'
```

命令会打印模型 ID 数组。下例对应两款模型均已开通的 Key。

```json
["doubao-seedance-2-0-260128", "doubao-seedance-2-5-260628"]
```

只返回一项，就使用该项的完整 ID。HTTP 200 且 `data` 为空数组时，当前 Key 没有可用的方舟原生视频模型，可在控制台核对密钥的分组和模型权限。HTTP 401 表示鉴权失败，请检查 Bearer 请求头和密钥。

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

HTTP 200 时返回方舟任务号。后续查询和对账均使用这个 `id`。

```json
{"id": "cgt-<任务号>"}
```

| 请求字段 | 类型 | 说明 |
| --- | --- | --- |
| `model` | string，必填 | 模型 ID。 |
| `content` | array，必填 | 文本、图像或音频内容。纯文本生成只需一个 `{"type":"text","text":"…"}` 元素，提示词最长 4,000 个字符。 |
| `resolution`、`duration` | string、integer | 普通任务默认 `720p`。省略时长时，2.0 默认为 5 秒，2.5 自动选择时长。 |
| `ratio` | string | `adaptive`、`21:9`、`16:9`、`4:3`、`1:1`、`3:4`、`9:16`。 |
| `seed` | integer | 随机种子，取值 −1 至 2147483647。 |
| `generate_audio`、`watermark` | boolean | 分别控制生成音轨和添加画面水印。 |
| `callback_url` | string | 接收任务状态通知的公网 HTTPS 地址。 |
| `return_last_frame` | boolean | 传 `true` 时，完成后可从 `content.last_frame_url` 取得末帧图片。 |
| `draft`、`output_format` | boolean、string | 2.5 支持 480p 样片。2.5 的输出格式可选 `mp4` 或 `mov`。 |
| `execution_expires_after`、`priority` | integer | 分别为任务执行时限（3600–259200 秒）和优先级（0–9）。 |
| `service_tier` | string | `default` 或 `flex`。 |
| `safety_identifier`、`tools` | string、array | 安全标识限 1–64 个可打印 ASCII 字符。工具支持 `[{"type":"web_search"}]`。 |

**参考音频**　使用 `{"type":"audio_url","audio_url":{"url":"…"},"role":"reference_audio"}`。2.0 每单最多 9 张图和 3 段音频，使用音频时需同时提供参考图。2.5 最多 30 张图和 10 段音频，图像或音频参考可指定 `omni_reference_task_type: "reference"`。

**2.5 样片**　创建时传 `draft: true`，样片分辨率为 `480p`。样片成功后，使用相同模型再次创建任务，`content` 只传 `[{"type":"draft_task","draft_task":{"id":"cgt-<样片任务号>"}}]`。正式片继承样片生成参数，输出 `1080p`。

### 用方舟生成 4K 视频

用 Seedance 2.5 生成一段 4 秒的 4K 视频。下面的命令保存并打印本次任务的 `cgt-…` 编号。

```bash
ARK_ID=$(curl --fail-with-body -sS "$MODELSPAN_ORIGIN/api/v3/contents/generations/tasks" \
  -H "Authorization: Bearer $MODELSPAN_API_KEY" -H 'Content-Type: application/json' \
  -d '{
    "model": "doubao-seedance-2-5-260628",
    "content": [{"type": "text", "text": "日光掠过山脊，镜头缓慢前移。"}],
    "resolution": "4k",
    "duration": 4
  }' | jq -er '.id // empty') && echo "$ARK_ID"
```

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

只指定开头时，保留 `first_frame`，删去 `last_frame`。2.5 的首尾帧任务使用 `adaptive` 比例，也可省略 `ratio`。同一任务中，首尾帧不能与其他参考图或参考音频混用。

### 查询任务与下载原片

`GET /api/v3/contents/generations/tasks/{id}`

运行上面任一条 curl 创建命令后，可在同一终端查询 `ARK_ID`。状态为 `succeeded` 时，读取 `content.video_url`。

```bash
curl --fail-with-body -sS "$MODELSPAN_ORIGIN/api/v3/contents/generations/tasks/$ARK_ID" \
  -H "Authorization: Bearer $MODELSPAN_API_KEY" \
  | jq '{id, status, resolution, duration, content, error}'
```

使用前文的 Python SDK 创建任务时，可用下列代码轮询 `job.id`。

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

以下为一笔 Seedance 2.0 参考图任务的成功响应节选。任务号和签名地址已脱敏。

```json
{
  "id": "cgt-<任务号>",
  "model": "doubao-seedance-2-0-260128",
  "status": "succeeded",
  "content": {
    "video_url": "https://ark-acg-cn-beijing.tos-cn-beijing.volces.com/<对象路径>?<签名参数>"
  },
  "resolution": "480p",
  "duration": 4,
  "ratio": "9:16",
  "usage": {"completion_tokens": 40594, "total_tokens": 40594}
}
```

`queued` 表示排队中，`running` 表示正在生成。`failed`、`expired`、`cancelled` 均为终态，任务失败时可读 `error`。成功时，`content.video_url` 指向火山签名原片。对完整签名地址发起 GET，可在链接过期前下载文件。下载请求无需 API Key。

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

## New API 默认视频接口

从 `POST /v1/videos` 创建任务，保存返回的 `task_…` 编号。查询成功后，成片地址在响应顶层的 `video_url`。以下命令在 Bash 中运行。

### 查询可用模型

`GET /v1/models` 返回当前密钥可调用的模型。Seedance 标准版在本接口使用 `seedance-2-0`、`seedance-2-5`。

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
| `image_urls` | string[] | 每项为公网 HTTPS 图片地址或已就绪的 ModelSpan 素材 URI。纯文本生成时省略。2.0 最多 9 张，2.5 最多 30 张。各项均作参考图，图片顺序不指定首尾帧。指定开头和结尾请用[方舟首尾帧示例](#用两张图指定首尾帧)。 |
| `seconds` | integer | 2.0 支持 4–15 秒，默认 4 秒。2.5 支持 4–30 秒，默认 5 秒。`duration` 与 `seconds` 同义，同时传入时取值须相等。 |
| `resolution` | string | 默认 `480p`。可选 `480p`、`720p`、`1080p`。2.5 还支持 `4k`。 |
| `ratio` | string | `adaptive`、`21:9`、`16:9`、`4:3`、`1:1`、`3:4`、`9:16`。 |
| `seed` | integer | 随机种子，取值范围 −1 至 2147483647。 |
| `generate_audio`、`watermark` | boolean | 分别控制是否生成音轨、是否添加水印。 |
| `callback_url` | string | 接收任务状态通知的公网 HTTPS 地址。回调使用本接口的 `task_…` 编号。 |
| `draft` | boolean | 2.5 可传 `true` 创建 480p 样片。 |
| `n` | integer | 单次请求生成一个视频。可省略，传入时取 `1`。 |

### 用 New API 生成 4K 视频

用 `seedance-2-5` 提交 4 秒的 4K 文生视频。`seconds` 和 `resolution` 放在 JSON 顶层。命令保存并打印 `task_…` 编号，可直接接着运行下方的查询脚本。

```bash
VIDEO_ID=$(curl --fail-with-body -sS "$MODELSPAN_ORIGIN/v1/videos" \
  -H "Authorization: Bearer $MODELSPAN_API_KEY" -H 'Content-Type: application/json' \
  -d '{
    "model": "seedance-2-5",
    "prompt": "日光掠过山脊，镜头缓慢前移。",
    "resolution": "4k",
    "seconds": 4
  }' | jq -er '.id // empty') && echo "$VIDEO_ID"
```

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

## ModelSpan 参考图素材库

单次使用的参考图可以直接传公网 HTTPS 地址。需要反复使用同一张图时，可将图片注册到 ModelSpan 素材组。注册成功后得到一个图片 ID。图片处理完成后，用 `data.uri` 引用它。

方舟原生私有素材库（`CreateAsset`、`asset-…`）暂未开放。使用方舟 SDK 时，可以直接将公网图片地址传入 `content[].image_url.url`。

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
| `active` | 复制 `data.uri`（格式为 `asset://<图片 UUID>`），填入 New API 视频请求的 `image_urls` 数组。该字段也接受公网 HTTPS 图片地址。 |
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
