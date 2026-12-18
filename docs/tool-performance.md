# Local tool performance

Run `go test ./internal/tools -run '^$' -bench ToolWorkflow -benchmem -benchtime=100ms -count=5`. The table reports medians on Linux amd64, Go 1.23.0, i7-1165G7. Timing is descriptive. Compare on the same machine. Run TestWorkflowFixtures for correctness.

The fixture uses one five-line test file two levels deep and 64 generated Go files in .cache. Find follows a known route. Scope filters generated hits on the caller side in the baseline. Context reads two lines either side of a known hit. Edit includes a verification read with reset outside timing. Log feeds 128 KiB plus markers directly to the shell writer, excluding process startup. The baseline loses the final marker. Calls are scripted registry invocations, not model turns. Results count output text only. Schema size measures JSON for the enabled registry once.

| Issue | Scenario | Calls | Result bytes | Schema bytes | ns/op | B/op | allocs/op |
|---|---|---:|---:|---:|---:|---:|---:|
| 167 | find | 3 | 25 | 6333 | 16827 | 4136 | 61 |
| 167 | scope | 1 | 1434 | 6333 | 1147886 | 4385525 | 1129 |
| 167 | context | 2 | 86 | 6333 | 51612 | 138740 | 99 |
| 167 | edit | 3 | 72 | 6333 | 417870 | 11142 | 154 |
| 167 | log | 0 | 65569 | 6333 | 43661 | 204955 | 5 |
| 168 | scope | 1 | 26 | 6578 | 35221 | 71071 | 78 |
| 169 | find | 1 | 17 | 7137 | 60155 | 11086 | 202 |
| 170 | context | 1 | 134 | 7292 | 35118 | 71214 | 73 |
| 171 | edit | 1 | 24 | 7756 | 159780 | 5450 | 81 |
| 172 | log | 0 | 8179 | 7972 | 6718 | 22755 | 7 |
| final | find | 1 | 17 | 7972 | 63525 | 11079 | 202 |
| final | scope | 1 | 26 | 7972 | 37265 | 71068 | 78 |
| final | context | 1 | 134 | 7972 | 36323 | 71361 | 73 |
| final | edit | 1 | 24 | 7972 | 139189 | 5451 | 81 |
| final | log | 0 | 8179 | 7972 | 6256 | 22753 | 7 |

## Choosing options

- To find paths, use `list` with `{"recursive":true,"include":"*_test.go","exclude_dirs":[".cache"]}`. A recursive walk costs more than following an already known path in this fixture. It avoids two scripted calls when discovering a file. Filters and paging require `recursive:true`; pages default to 100 results (maximum 1000) and continue with the `offset` printed in the result. `include` is a case-sensitive filename glob, `exclude_dirs` takes at most 32 literal directory basenames, and `.git`, `node_modules`, and `vendor` are always pruned. Symlinked entries are skipped in recursive listings, and incomplete listings say how many paths were skipped.
- To see nearby code, use `search` with `{"pattern":"needle","include":"*.go","exclude_dirs":[".cache"],"context_lines":2}`. The fixture returns 134 bytes versus 86 for search plus read and 26 for the bare scoped hit. Repeating paths helps locate lines but adds bytes. Keep filters and context settings when passing the next offset; offsets count matching lines, not context lines. `context_lines` is 0-10 lines on each side (`>` marks the hit), filenames are filtered before files are opened, and excluded directories are pruned during the walk. A page that does not fit reports `[context trimmed to fit output limit]` after the hits it kept.
- To edit one file, use `edit` with `{"path":"a.txt","old_text":"one","new_text":"ONE","additional_edits":[{"old_text":"two","new_text":"TWO"}]}`. Validation precedes one write. This does not protect against concurrent external changes or interrupted writes.
- For a verbose build, use `shell` with `{"command":"go test ./...","output_mode":"head_tail","max_output_bytes":8192}`. Split mode keeps roughly one quarter from the beginning and the rest from the end. Use `tail` when only final diagnostics matter. Explicit budgets include the omission notice. Without either option the existing 64 KiB prefix behavior is unchanged. Capture adds two allocations in this fixture but keeps the failure visible with less memory.

The four registry workflows together use four calls versus nine at baseline. Enabled schema JSON grew by 1,639 bytes. Actual token usage, cache effects and model turns depend on the provider and workload. The timing data excludes model and network latency.

The table stops at the Issue 172 `final` rows. Anchored edits (below) added tool parameters, and the `/tmp` write exception changed tool descriptions and behavior, after those rows were measured, so treat the `final` schema size as the pre-anchor baseline and re-run the benchmark on your own machine before quoting current schema bytes.

## Editing repeated or whitespace-sensitive lines

By default, exact text wins. If matching fails, single-target rules can match unique whole lines with trailing whitespace differences or consistent indentation changes. Keep the relative indentation of the replacement. Check the resulting diff, especially for indentation-sensitive code and multiline strings. A failed match can show an escaped comparison of the first difference in the closest block, labelled `old_text:` and `file:` with a precise reason such as leading indentation, trailing whitespace, or letter case. When a block matches except for inconsistent indentation, the failure names the differing line (the matched block start is given too) and shows both lines so the file can be re-read and copied as raw text; incompatible indentation in `new_text` instead names the replacement line to fix. Ambiguous locations are withheld.

For repeated lines or when preserving precise indentation matters, call `read` with `{"path":"a.go","offset":4,"limit":3,"anchors":true}`. Copy the references before the tabs into an anchored `edit`. For example, using illustrative references:

```json
{"path":"a.go","anchors":true,"old_text":"4#0123456789abcdef0123..6#fedcba9876543210fedc","new_text":"\treturn nil"}
```

A single reference selects one whole line. Two references separated by `..` select an inclusive range. Provide the desired indentation. A nonempty replacement inherits a final line break if the selected range had one. Empty text deletes the selected lines. With `additional_edits`, use references from the same snapshot for every rule. Overlaps and `replace_all` are rejected.

The reference checks the resolved path and raw bytes through the selected line. After a change at or before the end of the range, read again. Changes later in the file do not invalidate earlier references. This check runs against the snapshot read by the edit tool and cannot prevent another process writing afterward.
