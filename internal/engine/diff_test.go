package engine

import (
	"maps"
	"testing"
)

func TestDiffFiles(t *testing.T) {
	const text = `diff --git a/lib/gone.txt b/lib/gone.txt
deleted file mode 100644
index 111..000
--- a/lib/gone.txt
+++ /dev/null
@@ -1,3 +0,0 @@
-one
--- a/not-a-file
-three
diff --git a/lib/old.txt b/lib/new name.txt
similarity index 90%
rename from lib/old.txt
rename to lib/new name.txt
--- a/lib/old.txt
+++ b/lib/new name.txt	
@@ -3 +3,2 @@ func x
-a
+++ b/not-a-file
+c
\ No newline at end of file
@@ -20,2 +21,3 @@

 a
+b
diff --git a/pkg/__init__.py b/pkg/__init__.py
new file mode 100644
index 000..000
diff --git "a/caf\303\251 \"x\".go" "b/caf\303\251 \"x\".go"
--- "a/caf\303\251 \"x\".go"
+++ "b/caf\303\251 \"x\".go"
@@ -0,0 +1 @@
+x
`
	for _, c := range []struct {
		text string
		want map[string]int
	}{
		{text, map[string]int{"lib/gone.txt": 0, "lib/old.txt": 0, "lib/new name.txt": 23, "pkg/__init__.py": 0, `café "x".go`: 1}},
		{"diff --git i/x.go w/x.go\n--- i/x.go\n+++ w/x.go\n@@ -1 +1,9 @@\n", map[string]int{"x.go": 9}},                             // diff.mnemonicPrefix
		{"diff --git a/x.go a/x.go\n--- a/x.go\n+++ a/x.go\n", map[string]int{"a/x.go": 0}},                                          // diff.noprefix
		{"--- x.go\t2026-01-01 00:00:00\n+++ x.go\t2026-01-02 00:00:00\r\n@@ -1,2 +1,2 @@\n a\n-b\n+c\n", map[string]int{"x.go": 2}}, // diff -u
		{"Plain text.\n@@ -1 +1 @@\n--- \ndiff --git \ndiff --git x\n@@ -x +y,-1 @@\n@@ -1\n+++ \"\\q\"\n", map[string]int{}},        // nonsense
		{"# Notes\n--- notes\n+++ more\n--- a\n+++ b\n\nrename from x\n", map[string]int{}},                                          // Markdown
		{"--- \"\\q\"\n+++ b\n@@ -1 +1 @@\n-x\n+y\n--- notes\n", map[string]int{`"\q"`: 0, "b": 1}},
		{"diff --git a/a b/a\n+++ b/a\n@@ -1,99999999999999999999 +5 @@\ndiff --git a/b b/b\n", map[string]int{"a": 5, "b": 0}}, // a hunk that is cut off
	} {
		if got := diffFiles(c.text); !maps.Equal(got, c.want) {
			t.Errorf("%.40q: got %v, want %v", c.text, got, c.want)
		}
	}
}
