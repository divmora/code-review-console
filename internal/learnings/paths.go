package learnings

import (
	"regexp"
	"strings"
)

// PathDir is the folder every file a learning's path matches is in, with a
// trailing slash ("" = the whole repository).
func PathDir(pattern string) string {
	p := cleanPath(pattern)
	if strings.ContainsAny(p, ",") || !strings.Contains(p, "/") {
		return ""
	}
	if i := strings.IndexAny(p, `*?[{\`); i >= 0 {
		p = p[:i]
	}
	return p[:strings.LastIndex(p, "/")+1]
}

func cleanPath(p string) string {
	return strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(p), "./"), "/")
}

// PathMatcher returns a function that reports whether a file is one a
// learning's path means. The path goes to the model as written, so this
// reads it generously: letter case is ignored, a name without a folder
// matches anywhere, and a folder matches everything in it. ok is false for
// patterns it can't read ([classes], escapes, unbalanced braces).
func PathMatcher(pattern string) (match func(file string) bool, ok bool) {
	p := strings.TrimSuffix(cleanPath(pattern), "/")
	if p == "" || strings.ContainsAny(p, `[]\`) {
		return nil, false
	}
	var b strings.Builder
	depth := 0
	b.WriteString("(?i)^(?:")
	if !strings.Contains(p, "/") {
		b.WriteString("(?:.*/)?")
	}
	for i := 0; i < len(p); i++ {
		switch c := p[i]; {
		case strings.HasPrefix(p[i:], "**/"):
			b.WriteString("(?:.*/)?")
			i += 2
		case strings.HasPrefix(p[i:], "**"):
			b.WriteString(".*")
			i++
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?':
			b.WriteString("[^/]")
		case c == '{':
			depth++
			b.WriteString("(?:")
		case c == '}' && depth > 0:
			depth--
			b.WriteString(")")
		case c == '}':
			return nil, false
		case c == ',' && depth > 0:
			b.WriteString("|")
		case c == ',': // a list of patterns
			for i+1 < len(p) && p[i+1] == ' ' {
				i++
			}
			b.WriteString("|(?:.*/)?")
		default:
			b.WriteString(regexp.QuoteMeta(p[i : i+1]))
		}
	}
	if depth != 0 {
		return nil, false
	}
	b.WriteString(")(?:/?|/.*)$")
	re, err := regexp.Compile(b.String())
	if err != nil {
		return nil, false
	}
	return re.MatchString, true
}
