package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
)

func (r *Registry) edit(ctx context.Context, arguments json.RawMessage) (string, error) {
	result, err := r.editDetailed(ctx, arguments)
	return result.Output, err
}

func (r *Registry) editDetailed(ctx context.Context, arguments json.RawMessage) (ExecutionResult, error) {
	var args struct {
		Path       string `json:"path"`
		OldText    string `json:"old_text"`
		NewText    string `json:"new_text"`
		ReplaceAll bool   `json:"replace_all"`
	}
	if err := decode(arguments, &args); err != nil {
		return ExecutionResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return ExecutionResult{}, err
	}
	if args.OldText == "" {
		return ExecutionResult{}, errors.New("old_text must not be empty")
	}
	path, err := r.resolveForWrite(ctx, args.Path)
	if err != nil {
		return ExecutionResult{}, err
	}
	data, err := r.readFile(path)
	if err != nil {
		return ExecutionResult{}, err
	}
	matches, tolerance := locateEditMatches(data, args.OldText)
	if len(matches) == 0 {
		return ExecutionResult{}, missingOldTextError(data, args.OldText)
	}
	if len(matches) > 1 && !args.ReplaceAll {
		return ExecutionResult{}, fmt.Errorf("old_text must occur exactly once; found %d occurrences; include more surrounding lines to select one, or set replace_all=true", len(matches))
	}
	base := args.NewText
	if tolerance&editTolerateGutter != 0 {
		base = stripGutters(base)
	}
	replacements := make([][]byte, 0, len(matches))
	for _, match := range matches {
		replacement := []byte(base)
		if tolerance != 0 {
			// A tolerated mismatch means the model could not see the file's
			// real line endings, so align new_text with each matched span
			// rather than with the first one.
			replacement = withLineEnding(base, lineEndingAt(data, match.start))
		}
		replacements = append(replacements, replacement)
	}
	updated, err := spliceMatches(data, matches, replacements)
	if err != nil {
		return ExecutionResult{}, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return ExecutionResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return ExecutionResult{}, err
	}
	if err := r.writeFile(path, updated, info.Mode().Perm()); err != nil {
		return ExecutionResult{}, err
	}
	return ExecutionResult{Output: fmt.Sprintf("edited %s%s", args.Path, editNoteSuffix(tolerance.note())), Diff: unifiedDiff(args.Path, data, updated, true), ChangedFiles: []string{r.changedFilePath(path)}}, nil
}

// editNoteSuffix reports a tolerated old_text mismatch so a fallback is never
// silent.
func editNoteSuffix(note string) string {
	if note == "" {
		return ""
	}
	return " (" + note + ")"
}
