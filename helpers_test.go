package tracing

import "runtime"

func runtimeYield() { runtime.Gosched() }
