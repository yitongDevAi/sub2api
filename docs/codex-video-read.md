# Codex OAuth 视频读取

网关把 MP4 上传到 ChatGPT 账号的文件服务，再由 `video_understanding.video_view` 按时间窗取出画面和视频自带的原声，送入后续推理。需要先为账号、渠道或全局开启视频读取桥接。

## 两种提交方式

**Base64 直传**：直接请求 `POST /v1/responses`，不需要声明工具，也不需要先上传文件。

```json
{
  "model": "gpt-6.3-astra",
  "stream": false,
  "store": false,
  "input": [{"role": "user", "content": [
    {"type": "input_video", "video_url": "data:video/mp4;base64,..."},
    {"type": "input_text", "text": "描述画面和对白。"}
  ]}]
}
```

网关解码后放入临时文件区，请求结束即删除。`video_url` 是远程地址时不做处理，按原有路由转发。

**文件上传**：先 `POST /v1/files`（`purpose=user_data`），再用 `input_video_reference` 和服务端 `video_read` 工具引用返回的文件 ID。

## Chat Completions

启用视频读取的 OpenAI OAuth 账号也可通过 `POST /v1/chat/completions` 提交单个内嵌 MP4。使用一条 user 消息，包含文本和视频，返回 `choices[0].message.content`。视频不支持流式响应、远程链接或混用其他工具。

```json
{
  "model": "gpt-6.3-astra",
  "stream": false,
  "messages": [{"role": "user", "content": [
    {"type": "text", "text": "请描述画面并逐字转写原声。"},
    {"type": "video_url", "video_url": {"url": "data:video/mp4;base64,..."}}
  ]}]
}
```

独立音频可使用 `{"type":"input_audio","input_audio":{"format":"wav","data":"..."}}`，data 只填 Base64。也支持 `{"type":"audio_url","audio_url":{"url":"data:audio/wav;base64,..."}}`。支持 WAV 和 MP3，可与图片和文本组合。无法识别的音频格式会返回参数错误。Chat 独立音频和视频原声音轨走不同的处理流程。

## 原声

- 默认只读画面。在新建或编辑 OpenAI OAuth 账号时勾选「按需读取视频原声」，对应账号 `extra` 里的 `"codex_video_read_audio": true`。需要同时启用视频读取桥接，并确认该账号可以调用目标模型和视频工具。API Key 中继行为不变。
- 开启后，模型通过内部工具参数 `include_audio` 为每个时间窗选择是否收听原声。客户端无需增加参数或单独上传音频。可直接提问「视频中展示了什么？请同时逐字写出原声中的对白，无法听清时请说明。」
- 响应中 `video_read_call.modalities` 为 `["frames","audio"]` 表示这一段原声已送入模型，`audio.start_seconds` 和 `audio.end_seconds` 是实际返回的音频时间范围。只有 `["frames"]` 表示该次只读取了画面，不能证明已识别原声。
- 没有音轨、静音或原声格式不可用时，仍返回画面结果，并告知模型没有可用原声。
- 单次读取超过 30 秒的时间窗只取画面。每个请求最多读取 4 次，所以最多能听到约 2 分钟的原声。
- 画面内容审核不覆盖语音内容。读取原声会增加上游用量。关闭原声读取时，上传给视频工具的原始 MP4 仍可能含有音轨。

- 上游将较长的音轨切成多个 10 秒的 WAV 片段。网关校验连续片段的头部、长度、音频参数与总时长，保留开头静音，在同一窗口内按顺序合为一段 PCM16 WAV。可用的 MP4 时长会提供给模型，帮助判断何时读到片尾。

## 传输与回归

- 对直连 Codex 的 OAuth 账号，在账号编辑页启用请求压缩（`codex_request_compression`）。按账号生效，使用 Zstd 压缩最终推理请求体，上传的 MP4 文件本身保持原样。未启用的账号沿用原传输方式。缓存命中仍需要传输请求，压缩不改变请求内容或默认指令。
- 用同一账号、代理、长上下文与缓存键交替开关压缩。排除首次预热，记录实际缓存命中、请求体字节、写完请求、收到响应头和首个文本增量的时间。调试日志 `codex responses transport` 仅记录大请求的长度、耗时等元数据，写完请求的耗时包含连接建立。首个文本增量需在客户端另测。
- 跨过 10 秒分片边界测试，分别覆盖短但大于 1 MB、25/30 秒但小于 1 MB、超过 30 秒且尾段才有声音的样本。对比直传、文件引用和 Chat，逐项核对画面与对白，不能只检查 HTTP 状态。

## 限制

- 仅支持非流式 HTTP 请求，每个请求一个 MP4，解码后不超过 32 MiB。
- 不能与其他工具、`previous_response_id` 或后台执行同时使用。

原声处理参考 [ranxi2001/sub2api#1362](https://github.com/ranxi2001/sub2api/pull/1362) 和 [Wei-Shaw/sub2api#9681](https://github.com/Wei-Shaw/sub2api/pull/9681)。
