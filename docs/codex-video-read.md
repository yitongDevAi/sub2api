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

## 原声

- 直连 OAuth 账号默认同时读取画面和原声。要对单个账号关闭，在账号 `extra` 里设置 `"codex_video_read_audio": false`。
- 响应中 `video_read_call.modalities` 为 `["frames","audio"]` 表示这一段原声已送入模型；只有 `["frames"]` 表示没有读到可用原声。
- 没有音轨、静音或原声格式不可用时，仍返回画面结果，并告知模型没有可用原声。
- 单次读取超过 30 秒的时间窗只取画面。每个请求最多读取 4 次，所以最多能听到约 2 分钟的原声。
- 画面内容审核不覆盖语音内容。

## 限制

- 仅支持非流式 HTTP 请求，每个请求一个 MP4，解码后不超过 32 MiB。
- 不能与其他工具、`previous_response_id` 或后台执行同时使用。

原声处理移植自 [ranxi2001/sub2api#1362](https://github.com/ranxi2001/sub2api/pull/1362)。
