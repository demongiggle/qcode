# qcode documentation

Choose a starting point by task. If you have a failing request or a specific error, start with the [code map](code-map.md) and [past investigations](history/README.md).

## Use qcode

| Task | Guides |
| --- | --- |
| Get started | [Illustrated manual (PDF)](manual/qcode-user-manual.pdf) · [Command line](cli.md) · [Terminal interface](interface.md) |
| Connect a model | [Providers and named instances](providers.md) · [Configuration and precedence](configuration.md) |
| Plan and delegate | [Plan mode](plan-mode.md) · [Interactive questions](interactive-mode.md) · [Multi-agent sessions](agents.md) |
| Save and reuse knowledge | [Memos](memo.md) · [Learning](learning.md) · [Skills](skills.md) · [Skill Plan mode](skillplan.md) |
| Work across machines | [Browser control](remote-control.md) · [Web tools](web-tools.md) |
| Understand limits and data handling | [Context](context.md) · [Token usage](token-usage.md) · [Privacy](privacy.md) · [Trust model](trust-model.md) |

## Understand the system

- [Follow a request](architecture.md) from a prompt to a model, through tool calls, and into a saved session.
- [Find the implementation and tests](code-map.md) for a specific symptom.
- [Prompt caching](prompt-caching.md) explains what each protocol sends, what the provider reports, and which measurements are comparable.

## Change the implementation

- [Add or maintain a provider](extending-providers.md) covers registration, discovery, protocol selection, replay, and regression tests.
- [Build and release](build.md) and [regenerate the manual](manual/README.md).
- [Run cache benchmarks](cachebench.md) and interpret the measurements, or [benchmark local tool workflows](tool-performance.md) for `list`, `search`, `edit`, and `shell` options.
- [Author skills](skill-spec.md) using the [bundled examples](skills/).
- [Bottom panel design](design/bottom-panel/qcode-bottom-panel-spec.md) describes the intended layout. Check the [interface guide](interface.md) for shipped behavior.

## Investigate a regression

The [investigation index](history/README.md) groups symptoms, causes, and reproductions. Start there for [invalid Responses history](history/muse-replay.md), [planning questions](history/README.md#planning-questions), [scrolling during streaming](history/scrolling-plan.md), [historical cache measurements](history/cachebench-report.md), or [ChatGPT SIWC caching & WebSocket continuation](history/chatgpt-siwc-caching.md).

## Where to put a new document

Update the user guide when a command or visible behavior changes. Explain ownership and data flow in the architecture guide. Put implementation constraints and their tests in the relevant contributor guide. Record a difficult failure under `history/` with the symptom, trigger, evidence, cause, fix, and smallest useful regression test.

Link a new page from the appropriate section here. When a failure reveals a rule that future changes must preserve, link its investigation from the contributor guide. Keep historical results tied to their original revision and put current recommendations in the living guide.
