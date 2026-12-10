package tracing

import "net/http"

// HTTPHeaderCarrier 适配 http.Header 为跨进程传播载体。
type HTTPHeaderCarrier http.Header

// Get 实现 TextCarrier。
func (h HTTPHeaderCarrier) Get(key string) string {
	return http.Header(h).Get(key)
}

// Set 实现 TextCarrier。
func (h HTTPHeaderCarrier) Set(key, value string) {
	http.Header(h).Set(key, value)
}

// InjectHTTP 把 SpanContext 注入 HTTP 请求/响应头。
func InjectHTTP(sc SpanContext, h http.Header) {
	Inject(sc, HTTPHeaderCarrier(h))
}

// ExtractHTTP 从 HTTP 头解析 SpanContext。
func ExtractHTTP(h http.Header) (SpanContext, error) {
	return Extract(HTTPHeaderCarrier(h))
}
