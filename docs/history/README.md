# Past investigations

Use these records to reproduce a symptom and locate the test that protects the fix. The [documentation index](../README.md) points to current behavior and implementation guidance.

| Symptom or question | First check |
| --- | --- |
| HTTP 400 on `input[2]` after a model switch or resume | [Muse and incompatible reasoning history](muse-replay.md) explains how a tool call disappeared during encoding. |
| A planning question appears in the transcript without selectable options | [Planning questions](#planning-questions) distinguishes prose from malformed tool arguments. |
| Streaming output moves the line being read or PageUp stops working | [Scroll history during agent runs](scrolling-plan.md) records the viewport design from PR #16. See [current scrolling controls](../interface.md#scrolling). |
| A benchmark shows a cache benefit that is hard to reproduce | [Issue #82 report](cachebench-report.md) used synthetic fixtures. Compare the [baseline](cachebench-offline-baseline.jsonl), [candidate](cachebench-offline-candidate.jsonl), and [comparison](cachebench-offline-compare.json) before drawing conclusions about live usage. |
| ChatGPT SIWC shows zero/low `cached_tokens` or high quota burn over HTTP | [ChatGPT SIWC caching study](chatgpt-siwc-caching.md) compares `open-webui-chatgpt-siwc` vs `qcode`, records live SIWC quirks (`previous_response_id`, `stream_id`, 400 on breakpoints), and documents the WebSocket delta-continuation fix (PR #189). |

## Planning questions

A numbered list in assistant text can look like a question with options. The picker opens from a structured `ask_questions` call. Check the assistant's tool calls before debugging the UI. A prose question has no call. A malformed call may contain `choices` or combine several decisions into a single question. Inspect the parsed arguments and the next turn to see whether the correction succeeded.

The regression fixture in [planning_questions_test.go](../../internal/agent/planning_questions_test.go) exercises both paths. It checks that the repaired question opens once, offers two options, and defers a plan submitted alongside a malformed question. A separate test bounds repeated prose retries. See [runTurns](../../internal/agent/run.go) and the [plan mode guide](../plan-mode.md).

```sh
go test ./internal/agent -run 'TestPlanning(RepairsProseAndMalformedQuestions|RepeatedProseQuestionStopsAfterRetry)$'
```

## Adding an investigation

Name the visible symptom and the smallest sequence that triggers it. Record what distinguished the cause from other plausible explanations, which revision or issue established the behavior, and how to verify the fix. Use a sanitized fixture in the test suite. Link the test and the relevant [maintenance guide](../README.md#change-the-implementation) here.
