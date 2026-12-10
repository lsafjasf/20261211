package mixedkeys

import "math"

// referenceCompare intentionally does not use the production encoding or
// comparator. It is the independent semantic oracle for ordering tests.
func referenceCompare(a, b Key) int {
	if a.Kind != b.Kind {
		return sign(int(a.Kind) - int(b.Kind))
	}
	switch a.Kind {
	case KindNull:
		return 0
	case KindBool:
		switch {
		case a.Bool == b.Bool:
			return 0
		case !a.Bool:
			return -1
		default:
			return 1
		}
	case KindInt:
		return compareI64(a.Int, b.Int)
	case KindUint:
		return compareU64(a.Uint, b.Uint)
	case KindFloat:
		return referenceFloatCompare(a.Float, b.Float)
	case KindString:
		return compareString(a.String, b.String)
	case KindBytes:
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

func referenceFloatCompare(a, b float64) int {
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

func compareI64(a, b int64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}

func compareU64(a, b uint64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}

func compareString(a, b string) int {
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] != b[i] {
			return sign(int(a[i]) - int(b[i]))
		}
	}
	return sign(len(a) - len(b))
}
