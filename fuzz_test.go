package boundednested

import "testing"

func FuzzParse(f *testing.F) {
	seed, err := Encode(NewArray(
		newLeaf8(f, 1, 2, 3),
		NewArray(newLeaf8(f, 4)),
	))
	if err != nil {
		f.Fatal(err)
	}
	f.Add(seed)
	f.Add([]byte(Magic))
	f.Add(append([]byte(Magic), 8, 0, 0, 0, 0, 0, 0, 0, 1))

	f.Fuzz(func(t *testing.T, data []byte) {
		root, err := Parse(data)
		if err != nil {
			var classified *Error
			if !asError(err, &classified) || classified.Code == "" {
				t.Fatalf("unclassified error: %v", err)
			}
			return
		}
		checkNodeAccess(t, root)
	})
}

func checkNodeAccess(t *testing.T, node *Node) {
	t.Helper()
	if node == nil {
		t.Fatal("successful parse returned nil node")
	}
	if _, ok := node.Child(node.Count()); ok {
		t.Fatal("out-of-range child access succeeded")
	}
	if _, ok := node.Uint64At(node.Count()); ok {
		t.Fatal("out-of-range value access succeeded")
	}
	if node.IsArray() {
		for i := uint64(0); i < node.Count(); i++ {
			child, ok := node.Child(i)
			if !ok {
				t.Fatalf("declared child %d is inaccessible", i)
			}
			checkNodeAccess(t, child)
		}
	}
	if node.IsLeaf() && node.Count() > 0 {
		if _, ok := node.Uint64At(node.Count() - 1); !ok {
			t.Fatal("last declared value is inaccessible")
		}
	}
}

func asError(err error, target **Error) bool {
	for err != nil {
		if classified, ok := err.(*Error); ok {
			*target = classified
			return true
		}
		break
	}
	return false
}
