package tracing

import "time"

// maxAttrs 为单 Span 内联属性上限，超出部分忽略，
// 保证每条记录体积固定、缓冲内存可精确预估。
const maxAttrs = 4

// Attr 为 Span 的键值属性。
type Attr struct {
	Key   string
	Value string
}

// Record 为进入导出缓冲的不可变 Span 快照。
// 字段全部内联（定长数组），队列运转不产生新的堆分配。
type Record struct {
	TraceID   TraceID
	SpanID    SpanID
	ParentID  SpanID
	Name      [64]byte
	nameLen   uint8
	StartNano int64
	EndNano   int64
	Attrs     [maxAttrs]Attr
	attrCount uint8
}

// SpanName 拷贝出 Span 名称。
func (r *Record) SpanName() string {
	return string(r.Name[:r.nameLen])
}

// Attributes 返回已写入的属性。
func (r *Record) Attributes() []Attr {
	return r.Attrs[:r.attrCount]
}

// Duration 返回 Span 持续时间。
func (r *Record) Duration() time.Duration {
	return time.Duration(r.EndNano - r.StartNano)
}

func (r *Record) setName(name string) {
	n := copy(r.Name[:], name)
	r.nameLen = uint8(n)
}

func (r *Record) addAttr(k, v string) {
	if int(r.attrCount) >= maxAttrs {
		return
	}
	r.Attrs[r.attrCount] = Attr{Key: k, Value: v}
	r.attrCount++
}
