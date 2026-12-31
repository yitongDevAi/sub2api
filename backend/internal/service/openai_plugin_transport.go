package service

import (
	"log/slog"
	"net/http"
	"net/http/httptrace"
	"sync/atomic"
	"time"
)

func (s *OpenAIGatewayService) SetPluginManager(manager *PluginManager) {
	s.pluginManager = manager
}

// doOpenAIUpstream 只在 OpenAI OAuth 能力绑定已启用时把真实请求交给插件。
// 插件返回标准 http.Response，响应解析、错误映射、SSE 和计费仍由现有核心链处理。
func (s *OpenAIGatewayService) doOpenAIUpstream(request *http.Request, proxyURL string, account *Account) (*http.Response, error) {
	if s.pluginManager != nil {
		response, handled, err := s.pluginManager.RoundTripOpenAIOAuth(request.Context(), request, proxyURL, account)
		if handled {
			return response, err
		}
	}
	// Compress only what goes over the wire, after every step that reads or
	// rewrites the body (including plugins) has run.
	size := request.ContentLength
	started := time.Now()
	if err := applyCodexRequestCompression(request, account); err != nil {
		return nil, err
	}
	if size < 128<<10 || !isCodexResponsesUpstreamRequest(request) {
		return s.httpUpstream.Do(request, proxyURL, account.ID, account.Concurrency)
	}
	// Capture transport stages, not headers or prompt data. First text is
	// measured separately by the stream handler, after HTTP headers arrive.
	var written atomic.Int64
	written.Store(-1)
	send := time.Now()
	trace := &httptrace.ClientTrace{WroteRequest: func(info httptrace.WroteRequestInfo) {
		if info.Err == nil {
			written.Store(time.Since(send).Milliseconds())
		}
	}}
	request = request.WithContext(httptrace.WithClientTrace(request.Context(), trace))
	resp, err := s.httpUpstream.Do(request, proxyURL, account.ID, account.Concurrency)
	slog.DebugContext(request.Context(), "codex responses transport", "account_id", account.ID, "original_bytes", size, "wire_body_bytes", request.ContentLength, "prepare_ms", send.Sub(started).Milliseconds(), "write_complete_ms", written.Load(), "headers_or_error_ms", time.Since(send).Milliseconds(), "failed", err != nil)
	return resp, err
}

// doOpenAIAccountTestUpstream 让 OpenAI OAuth 账号测试与真实转发使用同一插件路径。
// API Key 和未命中插件的账号保持各自原有的 HTTPUpstream 行为。
func (s *AccountTestService) doOpenAIAccountTestUpstream(
	request *http.Request,
	proxyURL string,
	account *Account,
	useTLSFallback bool,
) (*http.Response, error) {
	if s.pluginManager != nil {
		response, handled, err := s.pluginManager.RoundTripOpenAIOAuth(request.Context(), request, proxyURL, account)
		if handled {
			return response, err
		}
	}
	if useTLSFallback {
		return s.httpUpstream.DoWithTLS(
			request,
			proxyURL,
			account.ID,
			account.Concurrency,
			s.tlsFPProfileService.ResolveTLSProfile(account),
		)
	}
	return s.httpUpstream.Do(request, proxyURL, account.ID, account.Concurrency)
}
