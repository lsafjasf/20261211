package main

import (
	"fmt"
	"math"
	"strconv"

	mixedkey "mixedkeys"
)

func generatedKey(index int, total int) mixedkey.Key {
	switch index % 10 {
	case 0:
		return mixedkey.IntKey(int64(index) - int64(total/2))
	case 1:
		return mixedkey.UintKey(uint64(index)*0x9e3779b97f4a7c15 + 17)
	case 2:
		return mixedkey.FloatKey((float64(index) - float64(total)/2) / 3.0)
	case 3:
		return mixedkey.StringKey(fmt.Sprintf("s/%08d/%c", index, rune(0x4e00+index%300)))
	case 4:
		return mixedkey.BytesKey([]byte{
			byte(index), byte(index >> 8), byte(index >> 16), byte(index >> 24),
		})
	case 5:
		return mixedkey.StringKey("prefix")
	case 6:
		return mixedkey.BoolKey(index&1 == 0)
	case 7:
		return mixedkey.NullKey()
	case 8:
		if index%64 == 8 {
			return mixedkey.FloatKey(math.NaN())
		}
		return mixedkey.StringKey(fmt.Sprintf("unicode-%d", index%1000))
	default:
		return mixedkey.BytesKey([]byte{0, byte(index), 0xff})
	}
}

func semanticID(key mixedkey.Key) string {
	switch key.Kind {
	case mixedkey.KindNull:
		return "n"
	case mixedkey.KindBool:
		if key.Bool {
			return "b1"
		}
		return "b0"
	case mixedkey.KindInt:
		return "i" + strconv.FormatInt(key.Int, 10)
	case mixedkey.KindUint:
		return "u" + strconv.FormatUint(key.Uint, 10)
	case mixedkey.KindFloat:
		bits := math.Float64bits(key.Float)
		if math.IsNaN(key.Float) {
			bits = math.Float64bits(math.NaN())
		}
		return "f" + strconv.FormatUint(bits, 16)
	case mixedkey.KindString:
		return "s" + strconv.Itoa(len(key.String)) + ":" + key.String
	case mixedkey.KindBytes:
		return "x" + fmt.Sprintf("%x", key.Bytes)
	default:
		return "?"
	}
}

func oracleCompare(a, b mixedkey.Key) int {
	if a.Kind != b.Kind {
		return sign(int(a.Kind) - int(b.Kind))
	}
	switch a.Kind {
	case mixedkey.KindNull:
		return 0
	case mixedkey.KindBool:
		switch {
		case a.Bool == b.Bool:
			return 0
		case !a.Bool:
			return -1
		default:
			return 1
		}
	case mixedkey.KindInt:
		switch {
		case a.Int < b.Int:
			return -1
		case a.Int > b.Int:
			return 1
		default:
			return 0
		}
	case mixedkey.KindUint:
		return signUint(a.Uint, b.Uint)
	case mixedkey.KindFloat:
		return oracleFloatCompare(a.Float, b.Float)
	case mixedkey.KindString:
		return compareText(a.String, b.String)
	case mixedkey.KindBytes:
		for i := 0; i < len(a.Bytes) && i < len(b.Bytes); i++ {
			if a.Bytes[i] != b.Bytes[i] {
				return sign(int(a.Bytes[i]) - int(b.Bytes[i]))
			}
		}
		return sign(len(a.Bytes) - len(b.Bytes))
	default:
		return 0
	}
}

func oracleFloatCompare(a, b float64) int {
	aNaN, bNaN := math.IsNaN(a), math.IsNaN(b)
	switch {
	case aNaN && bNaN:
		return 0
	case aNaN:
		return 1
	case bNaN:
		return -1
	case a < b:
		return -1
	case a > b:
		return 1
	}
	aBits, bBits := math.Float64bits(a), math.Float64bits(b)
	switch {
	case aBits == bBits:
		return 0
	case aBits>>63 != 0:
		return -1
	default:
		return 1
	}
}

func compareText(a, b string) int {
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] != b[i] {
			return sign(int(a[i]) - int(b[i]))
		}
	}
	return sign(len(a) - len(b))
}

func sign(value int) int {
	switch {
	case value < 0:
		return -1
	case value > 0:
		return 1
	default:
		return 0
	}
}

func signUint(a, b uint64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}
