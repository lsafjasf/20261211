package tracing

import (
	"context"
	"encoding/hex"
	"fmt"
	"strings"
)

// W3C Trace Context 头，traceparent 格式：
// version-traceid-spanid-flags，例如 00-<32hex>-<16hex>-01。
const (
	TraceParentHeader  = "traceparent"
	traceParentVersion = "00"
	flagSampled        = 0x01
)

// TextCarrier 为跨进程传播载体（HTTP header / map）。
type TextCarrier interface {
	Get(key string) string
	Set(key, value string)
}

// MapCarrier 是基于 map 的 TextCarrier 实现。
type MapCarrier map[string]string

// Get 实现 TextCarrier。
func (m MapCarrier) Get(key string) string { return m[key] }

// Set 实现 TextCarrier。
func (m MapCarrier) Set(key, value string) { m[key] = value }

// Inject 把 SpanContext 写入载体；缺失 TraceID 时跳过。
func Inject(sc SpanContext, carrier TextCarrier) {
	var zero TraceID
	if sc.TraceID == zero {
		return
	}
	flags := byte(0)
	if sc.Sampled {
		flags = flagSampled
	}
	value := fmt.Sprintf("%s-%s-%s-%02x",
		traceParentVersion,
		hex.EncodeToString(sc.TraceID[:]),
		hex.EncodeToString(sc.SpanID[:]),
		flags,
	)
	carrier.Set(TraceParentHeader, value)
}

// Extract 从载体解析 SpanContext；格式非法时返回错误。
func Extract(carrier TextCarrier) (SpanContext, error) {
	value := carrier.Get(TraceParentHeader)
	if value == "" {
		return SpanContext{}, fmt.Errorf("tracing: 缺少 %s 头", TraceParentHeader)
	}
	parts := strings.Split(strings.TrimSpace(value), "-")
	if len(parts) != 4 {
		return SpanContext{}, fmt.Errorf("tracing: traceparent 段数非法: %d", len(parts))
	}
	traceHex, spanHex, flagHex := parts[1], parts[2], parts[3]
	if len(traceHex) != 32 || len(spanHex) != 16 || len(flagHex) != 2 {
		return SpanContext{}, fmt.Errorf("tracing: traceparent 字段长度非法")
	}
	var sc SpanContext
	tidBytes, err := hex.DecodeString(traceHex)
	if err != nil {
		return SpanContext{}, fmt.Errorf("tracing: TraceID 非十六进制: %w", err)
	}
	sidBytes, err := hex.DecodeString(spanHex)
	if err != nil {
		return SpanContext{}, fmt.Errorf("tracing: SpanID 非十六进制: %w", err)
	}
	copy(sc.TraceID[:], tidBytes)
	copy(sc.SpanID[:], sidBytes)
	sc.Sampled = flagHex == "01"
	return sc, nil
}

// InjectContext 从 context 取 SpanContext 并注入载体。
func InjectContext(ctx context.Context, carrier TextCarrier) {
	if sc, ok := SpanContextFromContext(ctx); ok {
		Inject(sc, carrier)
	}
}

// ExtractIntoContext 解析载体并把 SpanContext 放入 context。
func ExtractIntoContext(ctx context.Context, carrier TextCarrier) (context.Context, error) {
	sc, err := Extract(carrier)
	if err != nil {
		return ctx, err
	}
	return ContextWithSpanContext(ctx, sc), nil
}
