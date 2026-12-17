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
