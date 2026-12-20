package tools

import (
	"errors"
	"fmt"
	"path"
	"regexp/syntax"
)

// fileNotFound says a file is missing and how to find it by name: the path
// is most often right but for its folder.
func fileNotFound(displayPath string) string {
	return fmt.Sprintf("file not found: %s (glob **/%s finds it by name)", displayPath, path.Base(normalizeRelativePath(displayPath)))
}

// editTargetNotFound is edit's missing file: write makes a new one, and the
// file may be in another folder.
func editTargetNotFound(displayPath string) error {
	return fmt.Errorf("file not found: %s; write creates a new file (glob **/%s finds one by name)", displayPath, path.Base(normalizeRelativePath(displayPath)))
}

// regexProblem reports a pattern grep cannot compile. Lookarounds and
// backreferences are what agents bring from other engines, and Go's error for
// them ("invalid named capture", "invalid or unsupported Perl syntax", "invalid
// escape sequence") does not say they do not exist here.
func regexProblem(err error) error {
	var parse *syntax.Error
	if errors.As(err, &parse) {
		switch parse.Code {
		case syntax.ErrInvalidNamedCapture, syntax.ErrInvalidPerlOp, syntax.ErrInvalidEscape:
			return fmt.Errorf("invalid regex pattern: %v; Go regexps (RE2) have no lookahead, lookbehind or backreferences", err)
		}
	}
	return fmt.Errorf("invalid regex pattern: %v", err)
}

// globProblem says what is wrong with a glob that did not compile, in the
// glob's terms: the regexp it was turned into is no business of the caller.
func globProblem(pattern string, err error) string {
	for i := 0; i < len(pattern); i++ {
		if pattern[i] != '[' {
			continue
		}
		_, next, ok := globCharClass(pattern, i)
		if !ok {
			return `a "[" has no closing "]"`
		}
		i = next - 1
	}
	return err.Error()
}
