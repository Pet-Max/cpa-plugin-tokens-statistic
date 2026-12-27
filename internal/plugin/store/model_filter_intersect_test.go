package store

import (
	"testing"
)

// IntersectModelFilter narrows one model filter by another: the result accepts
// exactly the stored model names both accept, in the narrowest spelling of the
// three (untitled, a named model, or one older unnamed-model spelling).
func TestIntersectModelFilter(t *testing.T) {
	for _, tc := range []struct {
		name             string
		leftKind, left   string
		rightKind, right string
		wantKind, want   string
		wantOK           bool
	}{
		{"nothing on the left is the right one", "", "", "named", "gpt-5", "named", "gpt-5", true},
		{"nothing on the right is the left one", "untitled", "", "", "", "untitled", "", true},
		{"the same named model", "named", "gpt-5", "named", "gpt-5", "named", "gpt-5", true},
		{"two named models", "named", "gpt-5", "named", "claude", "", "", false},
		{"the unnamed requests", "untitled", "", "untitled", "", "untitled", "", true},
		{"unnamed and a named model", "untitled", "", "named", "gpt-5", "", "", false},
		{"the same older spelling keeps its meaning", "", "__untitled__", "", "__untitled__", "", "__untitled__", true},
		{"the localized older spelling", "", "未标记模型", "", "未标记模型", "", "未标记模型", true},
		{"two different older spellings leave the unnamed requests", "", "__untitled__", "", "未标记模型", "untitled", "", true},
		{"older spelling and unnamed", "", "__untitled__", "untitled", "", "untitled", "", true},
		{"older spelling and the model that carries it", "", "__untitled__", "named", "__untitled__", "named", "__untitled__", true},
		{"older spelling and another named model", "", "__untitled__", "named", "gpt-5", "", "", false},
		{"older spelling and a named model that really is called so", "", "未标记模型", "named", "未标记模型", "named", "未标记模型", true},
		{"localized older spelling and unnamed", "", "未标记模型", "untitled", "", "untitled", "", true},
		{"localized older spelling and the sentinel", "", "未标记模型", "", "__untitled__", "untitled", "", true},
	} {
		kind, name, ok := IntersectModelFilter(ModelKind(tc.leftKind), tc.left, ModelKind(tc.rightKind), tc.right)
		if ok != tc.wantOK || kind != ModelKind(tc.wantKind) || name != tc.want {
			t.Fatalf("%s: got (%q, %q, %v), want (%q, %q, %v)", tc.name, kind, name, ok, tc.wantKind, tc.want, tc.wantOK)
		}
		if !ok {
			continue
		}
		// Every request both filters accept satisfies the result, and nothing else does.
		for _, model := range []string{"", "__untitled__", "未标记模型", "gpt-5", "claude"} {
			both := accepts(ModelKind(tc.leftKind), tc.left, model) && accepts(ModelKind(tc.rightKind), tc.right, model)
			if got := kind.matches(name, model); got != both {
				t.Fatalf("%s: model %q accepted by both filters: %v, by the intersection: %v", tc.name, model, both, got)
			}
		}
	}
	// Two filters overlap exactly when their intersection accepts anything.
	kinds := []ModelKind{"", ModelKindNamed, ModelKindUntitled}
	values := []string{"", "__untitled__", "未标记模型", "gpt-5"}
	for _, leftKind := range kinds {
		for _, leftValue := range values {
			for _, rightKind := range kinds {
				for _, rightValue := range values {
					_, _, ok := IntersectModelFilter(leftKind, leftValue, rightKind, rightValue)
					if overlap := ModelFiltersOverlap(leftKind, leftValue, rightKind, rightValue); overlap != ok {
						t.Fatalf("ModelFiltersOverlap(%q, %q, %q, %q) = %v but the intersection is %v", leftKind, leftValue, rightKind, rightValue, overlap, ok)
					}
				}
			}
		}
	}
}

// accepts reports whether a stored model satisfies a filter; a filter without
// a kind and without a value restricts nothing.
func accepts(kind ModelKind, value, model string) bool {
	return kind == "" && value == "" || kind.matches(value, model)
}
