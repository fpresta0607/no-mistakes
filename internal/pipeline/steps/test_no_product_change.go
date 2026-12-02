package steps

import (
	"fmt"
	"go/scanner"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/kunchenguid/no-mistakes/internal/git"
	"github.com/kunchenguid/no-mistakes/internal/pipeline"
)

// changeHasNoProductCode reports whether every file the change touches is a
// test file, a documentation file, or a Go file whose code is unchanged apart
// from its comments (issue #539). As for test.surface_paths, the complete
// changed-file set is read, never the ignore_patterns-filtered one, renames
// count on both sides, and the worktree is compared with the base. Any other
// file, and any file it cannot read, is product code.
func changeHasNoProductCode(sctx *pipeline.StepContext, baseSHA string) (bool, error) {
	changedFiles, err := git.Run(sctx.Ctx, sctx.WorkDir, "diff", "--name-only", "-z", "--no-renames", baseSHA)
	if err != nil {
		return false, fmt.Errorf("list changed files for the no-surface check: %w", err)
	}
	files := changedPathList(changedFiles)
	if len(files) == 0 {
		return false, nil
	}
	for _, file := range files {
		if isTestFile(file) || isUnderTestDirectory(file) || isDocumentationFile(file) {
			continue
		}
		if !isGoCommentOnlyChange(sctx, baseSHA, file) {
			return false, nil
		}
	}
	return true, nil
}

// isUnderTestDirectory reports whether a file lies in a directory that only
// tests read: a testdata or __tests__ folder at any depth, or a test or tests
// folder at the top of the repository. A test folder further down can be a
// product package, such as the code of a CLI's own test command.
func isUnderTestDirectory(file string) bool {
	dirs := strings.Split(path.Dir(file), "/")
	if dirs[0] == "test" || dirs[0] == "tests" {
		return true
	}
	return slices.ContainsFunc(dirs, func(dir string) bool { return dir == "testdata" || dir == "__tests__" })
}

// isDocumentationFile leaves out .mdx: an MDX page can import and run code.
func isDocumentationFile(file string) bool {
	switch strings.ToLower(path.Ext(file)) {
	case ".md", ".markdown", ".rst", ".adoc", ".asciidoc":
		return true
	}
	return false
}

// isGoCommentOnlyChange reports whether a Go file exists at the base and in the
// worktree with the same code, so the change to it is only to its comments or
// layout.
func isGoCommentOnlyChange(sctx *pipeline.StepContext, baseSHA, file string) bool {
	if path.Ext(file) != ".go" {
		return false
	}
	base, err := git.RunRaw(sctx.Ctx, sctx.WorkDir, "cat-file", "-p", baseSHA+":"+file)
	if err != nil {
		return false
	}
	head, err := os.ReadFile(filepath.Join(sctx.WorkDir, filepath.FromSlash(file)))
	if err != nil {
		return false
	}
	baseCode, isBaseCode := goCodeTokens(base)
	headCode, isHeadCode := goCodeTokens(head)
	return isBaseCode && isHeadCode && slices.Equal(baseCode, headCode)
}

// goCodeTokens returns Go source's tokens without its comments, except the
// comments the toolchain reads: a //go: or line directive, an //export or
// //extern line and a +build constraint. It reports false for source that does
// not scan, and for cgo, whose preamble is a comment the toolchain compiles.
func goCodeTokens(src []byte) ([]string, bool) {
	isValid := true
	fileSet := token.NewFileSet()
	var goScanner scanner.Scanner
	goScanner.Init(fileSet.AddFile("", fileSet.Base(), len(src)), src, func(token.Position, string) { isValid = false }, scanner.ScanComments)
	var tokens []string
	for {
		_, tok, literal := goScanner.Scan()
		if tok == token.EOF {
			return tokens, isValid
		}
		if tok == token.STRING && literal == `"C"` {
			return nil, false
		}
		if tok == token.COMMENT && !isGoToolchainComment(literal) {
			continue
		}
		tokens = append(tokens, tok.String()+" "+literal)
	}
}

func isGoToolchainComment(comment string) bool {
	for _, prefix := range []string{"//go:", "//line ", "/*line ", "//export ", "//extern ", "//+build", "// +build"} {
		if strings.HasPrefix(comment, prefix) {
			return true
		}
	}
	return false
}
