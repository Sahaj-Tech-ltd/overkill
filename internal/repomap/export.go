package repomap

// ExtractTags returns the definitions and identifier uses in one source file,
// using the same extractors as the repo map (go/parser for Go, line rules for
// JS/TS, Python, Rust and Java). Files in other languages return empty Tags.
// internal/codeintel reuses it for symbol extraction.
func ExtractTags(path string, src []byte) Tags { return extract(path, src) }

// LanguageOf names the extractor that handles path ("go", "js", "ts",
// "python", "rust", "java"), or "" when none does.
func LanguageOf(path string) string { return languageOf(path) }
