package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
)

func (r *Registry) edit(ctx context.Context, arguments json.RawMessage) (string, error) {
	result, err := r.editDetailed(ctx, arguments)
	return result.Output, err
}

type editRule struct {
	span    *editMatch
	OldText string  `json:"old_text"`
	NewText *string `json:"new_text"`
}

type editArgs struct {
	Path string `json:"path"`
	editRule
	Additional []editRule `json:"additional_edits"`
	Anchors    bool       `json:"anchors"`
	ReplaceAll bool       `json:"replace_all"`
}

func (args editArgs) validate() error {
	if len(args.Additional) > 15 || len(args.Additional) > 0 && args.ReplaceAll {
		return errors.New("additional_edits accepts up to 15 rules and cannot use replace_all")
	}
	if len(args.Additional) == 0 && args.OldText == "" {
		return errors.New("old_text must not be empty")
	}
	return nil
}

func (r *Registry) editDetailed(ctx context.Context, arguments json.RawMessage) (ExecutionResult, error) {
	var args editArgs
	if err := decode(arguments, &args); err != nil {
		return ExecutionResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return ExecutionResult{}, err
	}
	if err := args.validate(); err != nil {
		return ExecutionResult{}, err
	}
	path, err := r.resolveForWrite(ctx, args.Path)
	if err != nil {
		return ExecutionResult{}, err
	}
	return r.editAt(ctx, path, args)
}

func (r *Registry) editAt(ctx context.Context, path string, args editArgs) (ExecutionResult, error) {
	data, err := r.readFile(path)
	if err != nil {
		return ExecutionResult{}, err
	}
	if args.Anchors {
		if args.ReplaceAll {
			return ExecutionResult{}, errors.New("anchors cannot use replace_all")
		}
		rules := append([]editRule{args.editRule}, args.Additional...)
		if err := bindAnchors(data, path, rules); err != nil {
			return ExecutionResult{}, err
		}
		args.editRule, args.Additional = rules[0], rules[1:]
	}
	updated, tolerance, err := applyRules(data, args.editRule, args.Additional, args.ReplaceAll)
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

// All spans refer to the same original bytes. Never resolve a rule against
// the output of another replacement.
func applyRules(data []byte, first editRule, extra []editRule, all bool) ([]byte, editTolerance, error) {
	type change struct {
		editMatch
		text []byte
		rule int
	}
	var changes []change
	var tolerance editTolerance
	batch := len(extra) > 0
	for i, rule := range append([]editRule{first}, extra...) {
		if batch && (rule.OldText == "" || rule.NewText == nil) {
			return nil, 0, fmt.Errorf("rule %d requires nonempty old_text and explicit new_text", i+1)
		}
		if rule.span != nil {
			m := *rule.span
			changes = append(changes, change{m, anchoredText(*rule.NewText, data[m.start:m.end]), i + 1})
			continue
		}
		matches, tol := locateEditMatches(data, rule.OldText)
		if len(matches) == 0 && !all {
			matches, tol = spaceMatches(data, rule.OldText, false)
			if len(matches) == 0 {
				matches, tol = spaceMatches(data, rule.OldText, true)
			}
			if len(matches) > 1 {
				err := fmt.Errorf("ambiguous whitespace match (%d occurrences); include more surrounding lines", len(matches))
				if batch {
					err = fmt.Errorf("rule %d: %w", i+1, err)
				}
				return nil, 0, err
			}
		}
		if len(matches) == 0 {
			err := missingOldTextError(data, rule.OldText)
			if batch {
				err = fmt.Errorf("rule %d: %w", i+1, err)
			}
			return nil, 0, err
		}
		if len(matches) > 1 && !all {
			if batch {
				return nil, 0, fmt.Errorf("rule %d: old_text must occur exactly once; found %d occurrences", i+1, len(matches))
			}
			return nil, 0, fmt.Errorf("old_text must occur exactly once; found %d occurrences; include more surrounding lines to select one, or set replace_all=true", len(matches))
		}
		tolerance |= tol
		base := ""
		if rule.NewText != nil {
			base = *rule.NewText
		}
		if tol&editTolerateGutter != 0 {
			base = stripGutters(base)
		}
		for _, m := range matches {
			if tol&editTolerateIndent != 0 {
				old := rule.OldText
				if tol&editTolerateGutter != 0 {
					old = stripGutters(old)
				}
				adjusted, indentErr := adjustIndent(old, string(data[m.start:m.end]), base)
				if indentErr != nil {
					err := inconsistentIndentError(data, m, old, base, indentErr)
					if batch {
						err = fmt.Errorf("rule %d: %w", i+1, err)
					}
					return nil, 0, err
				}
				base = adjusted
			}
			text := []byte(base)
			if tol != 0 {
				text = withLineEnding(base, lineEndingAt(data, m.start))
			}
			changes = append(changes, change{m, text, i + 1})
		}
	}
	if batch {
		sort.Slice(changes, func(i, j int) bool { return changes[i].start < changes[j].start })
	}
	spans := make([]editMatch, len(changes))
	replacements := make([][]byte, len(changes))
	for i, c := range changes {
		if i > 0 && changes[i-1].end > c.start {
			return nil, 0, fmt.Errorf("rule %d overlaps rule %d", c.rule, changes[i-1].rule)
		}
		spans[i], replacements[i] = c.editMatch, c.text
	}
	updated, err := spliceMatches(data, spans, replacements)
	return updated, tolerance, err
}
