package tracing

import (
	"math/rand/v2"
	"sync/atomic"
)

// 封装原子与随机原语，便于在单一文件内审视热路径开销。

func atomicAddUint64(addr *uint64, delta uint64) uint64 {
	return atomic.AddUint64(addr, delta)
}

func atomicLoadUint64(addr *uint64) uint64 {
	return atomic.LoadUint64(addr)
}

func atomicStoreUint64(addr *uint64, v uint64) {
	atomic.StoreUint64(addr, v)
}

func putUint64(b []byte, v uint64) {
	_ = b[7] // 边界提示，编译器消除运行时检查
	b[0] = byte(v >> 56)
	b[1] = byte(v >> 48)
	b[2] = byte(v >> 40)
	b[3] = byte(v >> 32)
	b[4] = byte(v >> 24)
	b[5] = byte(v >> 16)
	b[6] = byte(v >> 8)
	b[7] = byte(v)
}

func uint64FromBytes(b []byte) uint64 {
	_ = b[7]
	return uint64(b[0])<<56 | uint64(b[1])<<48 | uint64(b[2])<<40 |
		uint64(b[3])<<32 | uint64(b[4])<<24 | uint64(b[5])<<16 |
		uint64(b[6])<<8 | uint64(b[7])
}

// randomIDState 返回一份进程级随机状态，仅用于标识前缀。
func randomIDState() [8]byte {
	var out [8]byte
	r := rand.Uint64()
	putUint64(out[:], r)
	return out
}

// mixID 把单调计数器与进程随机前缀做 SplitMix64 风格混合，
// 既保留唯一性（计数器单调），又避免 ID 可预测或在池复用场景碰撞。
func mixID(seq uint64, prefix [8]byte) uint64 {
	z := seq ^ uint64FromBytes(prefix[:])
	z += 0x9e3779b97f4a7c15
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}
