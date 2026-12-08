# QCODE — Bottom Panel UI Redesign

## 1. Objective

Redesign QCODE's bottom terminal user interface, including the prompt editor, capability indicators, execution indicator, keyboard shortcuts, and status bar.

The goal is a modern, minimalist, professional terminal-native developer interface with clear visual hierarchy, consistent spacing, and reduced visual noise.

Preserve all existing functionality, configuration, status information, and theme behavior.

## 2. Target Layout

![Bottom panel visual reference](qcode-bottom-panel-reference.png)

```text
╭─ STEER ───────────────────────────────────────── [AR] [REMOTE] [INTERACTIVE] ─╮
│ ❯ █                                                                           │
│                                                ↵ steer · ⇥ queue · ^C cancel  │
╰───────────────────────────────────────────────────────────────────────────────╯
 ● Waiting for model                                       inkling-2-small · max
 ◆ Ollama Cloud │ ~/workspace/qcode │ CTX ▰▰▰▰▰▰▰▰▰▱ ~93% │ STEP 0/99999 │ ↑1.5M ↓11K Σ1.5M
```

Treat this as a conceptual layout rather than a fixed-width template. The reference image illustrates one possible dark theme; its colors are not implementation requirements.

Separate information into four logical groups:

- Prompt editor and enabled capabilities.
- Execution state.
- Model configuration.
- Runtime metrics and environment information.

The layout must dynamically adapt to the existing status visibility configuration.

## 3. Prompt Editor

- Enclose the prompt editor within a subtle, rounded Unicode border.
- Replace `(Steer)>` with a clean `❯` symbol.
- Integrate the current input mode into the upper-left border.
- Integrate visible and enabled capability indicators into the upper-right border.
- Support dynamic height for multiline input.
- Provide sufficient horizontal padding.
- Place keyboard shortcuts at the bottom-right corner.
- Render shortcuts using the theme's secondary text style.
- Highlight the border when the input is focused.
- Preserve existing editing, navigation, history, and input behaviors.

Support visually distinct input modes:

| Mode | Semantic style | Placeholder |
|---|---|---|
| PROMPT | Primary | Ask anything... |
| STEER | Active operation | Guide the current task... |
| QUEUE | Queued operation | Add another task... |

Keyboard hints must dynamically reflect currently available actions.

All styles must be resolved through QCODE's existing theme system.

## 4. Capability Indicators

The existing interface contains three special status indicators:

| Existing indicator | Meaning | New indicator |
|---|---|---|
| `[AR]` | Automatic review enabled | AR |
| `REMOTE` | Remote interface enabled | REMOTE |
| `MODE INTERACTIVE` | LLM can ask questions during execution | INTERACTIVE |

Move these indicators into the upper-right corner of the prompt border.

### Visual design

Render each capability as a compact terminal-native tag.

Use theme-defined foreground, background, and emphasis styles.

Do not hardcode colors.

### Behavior

- Display AR according to its existing behavior.
- Display REMOTE and INTERACTIVE according to both their existing state semantics and status visibility settings.
- Do not reserve space for hidden or inactive indicators.
- Maintain the display order: AR, REMOTE, INTERACTIVE.
- Update indicators immediately when their underlying configuration changes.
- Reuse existing configuration and application state.
- Do not duplicate capability indicators in the status bar.
- REMOTE indicates that the remote interface is enabled, not necessarily that a remote client is connected.
- INTERACTIVE indicates that the LLM is permitted to ask questions, not that it is currently waiting for an answer.
- Preserve any additional operating modes already supported by QCODE.

Example configurations:

```text
╭─ PROMPT ──────────────────────────────────────╮

╭─ PROMPT ─────────────────────────────── [AR] ─╮

╭─ STEER ─────────────────────── [AR] [REMOTE] ─╮

╭─ STEER ──────── [AR] [REMOTE] [INTERACTIVE] ─╮
```

When terminal width is limited, progressively shorten capability indicators:

```text
[AR] [REMOTE] [INTERACTIVE]
[AR] [REMOTE] [INT]
[AR] [RMT] [INT]
```

If necessary, relocate visible indicators to an adjacent information row instead of allowing them to overlap the prompt mode or input content.

## 5. Execution Indicator

Replace the existing Waiting line with a compact semantic execution indicator.

Example states:

```text
● Ready
◌ Thinking...
◌ Waiting for model...
◌ Executing tool...
◌ Generating response...
◌ Waiting for user input...
● 2 prompts queued
● Completed
● Cancelled
● Error
```

Requirements:

- Use a lightweight animated spinner for active operations.
- Use a static indicator for inactive or completed states.
- Apply theme-defined semantic styles according to execution state.
- Display the current model and thinking level on the right side, subject to their respective visibility settings.
- Display visible model configuration even when the agent is idle.
- Derive execution status from actual application state.
- Only display execution states supported by the existing implementation.
- Avoid introducing an independent state machine.
- Distinguish interactive capability from actually waiting for user input.
- Preserve existing execution controls and behaviors.

Model and thinking level must be independently renderable.

```text
● Waiting for model              inkling-2-small · max
● Waiting for model                   inkling-2-small
● Waiting for model                               max
● Waiting for model
```

Do not render orphaned separators or empty placeholders when either field is hidden.

## 6. Status Information

The existing complete status line is:

```text
[AR] · REMOTE · MODE INTERACTIVE · Ollama Cloud · MODEL inkling-2-small · THINK max · WS ~/workspace/qcode · CTX ~93% left · STEP 0/99999 · TOK I:1.5M O:11K Σ:1.5M
```

Preserve all existing information while reorganizing its presentation.

| Field | Proposed presentation | Location | User-hideable |
|---|---|---|---|
| Automatic review | AR | Prompt border | Existing behavior |
| Remote enabled | REMOTE | Prompt border | Yes |
| Interactive mode | INTERACTIVE | Prompt border | Yes |
| Provider | ◆ Ollama Cloud | Status bar | Existing behavior |
| Model | inkling-2-small | Execution row | Yes |
| Thinking level | max | Execution row | Yes |
| Workspace | ~/workspace/qcode | Status bar | Yes |
| Context remaining | CTX ▰▰▰▰▰▰▰▰▰▱ ~93% | Status bar | Yes |
| Execution steps | STEP 0/99999 | Status bar | Yes |
| Input tokens | ↑1.5M | Status bar | Yes |
| Output tokens | ↓11K | Status bar | Yes |
| Total tokens | Σ1.5M | Status bar | Yes |

Do not remove or change the meaning of any existing status metric.

## 7. Status Visibility Configuration

QCODE already supports hiding individual status fields.

The following fields are independently configurable:

- Remote
- Mode
- Model
- Think
- Working directory
- Context
- Step
- Token

The existing visibility configuration must remain the single source of truth, even when a status field is relocated to another UI component.

### Requirements

- Reuse existing configuration keys, commands, defaults, and persistence mechanisms.
- Do not introduce a duplicate visibility configuration.
- Do not change existing configuration formats.
- Apply visibility settings before calculating component widths.
- Hidden fields must consume zero terminal cells.
- Hidden fields must not leave separators, padding, or empty placeholders.
- Update the layout when visibility settings change.
- Preserve existing visibility behavior for any additional status fields.
- Never reveal explicitly hidden fields as part of responsive or compact rendering.

### Examples

All fields visible:

```text
◆ Ollama Cloud │ ~/workspace/qcode │ CTX ▰▰▰▰▰▰▰▰▰▱ ~93% │ STEP 0/99999 │ ↑1.5M ↓11K Σ1.5M
```

Workspace and step hidden:

```text
◆ Ollama Cloud │ CTX ▰▰▰▰▰▰▰▰▰▱ ~93% │ ↑1.5M ↓11K Σ1.5M
```

Only context visible among configurable status-bar fields:

```text
◆ Ollama Cloud │ CTX ▰▰▰▰▰▰▰▰▰▱ ~93%
```

All optional status-bar fields hidden:

```text
◆ Ollama Cloud
```

The status bar must be composed dynamically rather than rendered from a fixed template.

Distinguish between:

- Configured visibility: whether the user permits a field to be displayed.
- Responsive visibility: whether a permitted field fits within the current terminal width.

Configured visibility always takes precedence.

## 8. Status Bar

Create a subtle, single-line status bar using the existing theme's appropriate background and foreground styles.

```text
◆ Ollama Cloud │ ~/workspace/qcode │ CTX ▰▰▰▰▰▰▰▰▰▱ ~93% │ STEP 0/99999 │ ↑1.5M ↓11K Σ1.5M
```

### Visual rules

- Group related information logically.
- Use consistent spacing and subtle separators.
- Remove redundant labels such as MODEL, THINK, WS, and TOK where their meanings remain clear.
- Retain CTX and STEP labels.
- Use secondary text styles for labels and separators.
- Use normal foreground styles for ordinary values.
- Highlight only actionable or important information.
- Avoid duplicating information displayed elsewhere.

### Context capacity

Represent remaining context capacity using a compact progress bar and percentage.

```text
CTX ▰▰▰▰▰▰▰▰▰▱ ~93%
CTX ▰▰▰▰▱▱▱▱▱▱ ~40%
CTX ▰▱▱▱▱▱▱▱▱▱ ~10%
```

Suggested semantic thresholds:

| Remaining context | Semantic style |
|---|---|
| Above 50% | Normal / healthy |
| 20–50% | Warning |
| Below 20% | Critical |

Resolve the actual colors through the theme system.

Preserve existing thresholds if QCODE already defines them.

Preserve the approximate indicator (`~`) when context capacity is estimated.

### Execution steps

Display the current and maximum execution steps.

```text
STEP 0/99999
STEP 128/99999
```

Do not abbreviate step counts in the standard layout.

Do not add a separate progress bar for execution steps.

### Token usage

Display all three token metrics by default when token visibility is enabled and sufficient terminal width is available.

```text
↑1.5M ↓11K Σ1.5M
```

- `↑`: Input tokens.
- `↓`: Output tokens.
- `Σ`: Total tokens.

Preserve existing token accounting semantics and number formatting.

Provide an ASCII-compatible fallback:

```text
I:1.5M O:11K T:1.5M
```

## 9. Theme Integration

QCODE already has a theme system. The redesign must integrate with it completely.

Do not hardcode RGB, hexadecimal, ANSI color indices, or theme-specific assumptions inside rendering components.

### Semantic styling

Resolve the following visual roles through the existing theme abstraction:

| UI element | Semantic role |
|---|---|
| Prompt background | Input surface |
| Prompt border | Border |
| Focused prompt border | Focus / accent |
| Prompt symbol | Primary accent |
| Input text | Primary foreground |
| Placeholder | Secondary foreground |
| Keyboard shortcuts | Muted foreground |
| Status bar background | Status surface |
| Status bar text | Normal foreground |
| Separators | Muted / border |
| Ready | Success |
| Waiting | Active / warning |
| Thinking | Activity |
| Queue | Queued activity |
| Error | Error |
| AR indicator | Enabled capability |
| REMOTE indicator | Remote capability |
| INTERACTIVE indicator | Interactive capability |
| Context capacity | Normal / warning / critical |

These are conceptual semantic roles, not mandatory new theme configuration keys.

### Implementation requirements

- Inspect the existing theme architecture before implementation.
- Reuse existing semantic styles wherever possible.
- Introduce new theme properties only when existing properties cannot express the required design.
- Define appropriate defaults and fallbacks for any new theme properties.
- Preserve compatibility with all existing themes and custom theme configurations.
- Support both light and dark themes.
- Preserve terminal default background and transparency behavior where applicable.
- Respect existing theme switching and reload behavior.
- Avoid creating a separate theme system for the bottom panel.
- Ensure the interface remains understandable without relying exclusively on color.

The redesign must look coherent across different themes, not just the current dark theme.

## 10. Responsive Layout

Adapt dynamically to different terminal dimensions and enabled status fields.

### Wide terminal

```text
◆ Ollama Cloud │ ~/workspace/qcode │ CTX ▰▰▰▰▰▰▰▰▰▱ ~93% │ STEP 0/99999 │ ↑1.5M ↓11K Σ1.5M
```

### Medium terminal

```text
Ollama Cloud │ ~/…/qcode │ CTX ~93% │ STEP 0/99999 │ ↑1.5M ↓11K Σ1.5M
```

### Narrow terminal

```text
Ollama Cloud │ CTX ~93% │ STEP 0/99999 │ Σ1.5M
```

Apply responsive transformations only to fields permitted by the existing visibility configuration.

Progressively reduce visual details:

1. Remove decorative icons.
2. Reduce separator spacing.
3. Abbreviate workspace paths.
4. Replace the context progress bar with a percentage.
5. Collapse detailed token counts into total token usage.
6. Hide lower-priority fields when necessary.

Information temporarily omitted due to terminal width should remain accessible through an appropriate existing detail-view mechanism.

Additional requirements:

- Calculate available terminal width dynamically.
- Use display-cell width rather than byte length.
- Correctly handle Unicode, CJK characters, and ANSI escape sequences.
- Never allow the status bar to wrap unintentionally.
- Prevent overlapping capability indicators and prompt labels.
- Preserve prompt visibility and essential execution information.
- Support terminal resizing during active execution.
- Ensure compatibility with tmux, GNU Screen, and standard terminal emulators.
- Provide graceful fallbacks for limited-color and ASCII terminals.
- Avoid layout shifts caused by frequently changing numeric values.
- Restore permitted fields automatically when sufficient width becomes available.

## 11. Compact Mode

Optionally support a compact layout for users who prefer maximizing conversation space.

```text
╭─ STEER ─────────────────────────── [AR] [RMT] [INT] ─╮
│ ❯ █                     ↵ steer · ⇥ queue · ^C cancel│
╰───────────────────────────────────────────────────────╯
 ● Waiting │ inkling-2-small · max
 Ollama Cloud │ CTX ~93% │ STEP 0/99999 │ Σ1.5M
```

Reuse the same rendering components, theme styles, application state, and status visibility configuration.

Do not introduce a separate visibility configuration for compact mode.

The standard layout should remain the default.

Compact mode is optional and should not increase implementation complexity significantly.

## 12. Architecture

Inspect the existing implementation before making changes.

Prefer a modular, maintainable architecture conceptually structured as follows:

```text
BottomPanel
├── PromptEditor
│   ├── ModeIndicator
│   ├── CapabilityIndicators
│   ├── TextInput
│   └── KeyHints
├── ExecutionIndicator
│   ├── ActivitySpinner
│   ├── ExecutionState
│   └── ModelInfo
└── StatusBar
    ├── ProviderInfo
    ├── WorkspaceInfo
    ├── ContextUsage
    ├── StepCounter
    └── TokenUsage
```

All components consume the existing shared:

```text
Application State
Status Visibility Configuration
Theme System
Terminal Dimensions
```

Recommended rendering pipeline:

```text
Application State
       ↓
Apply Configured Visibility
       ↓
Build Visible UI Segments
       ↓
Resolve Responsive Layout
       ↓
Apply Theme Styles
       ↓
Render
```

Adapt this structure to the existing codebase rather than forcing unnecessary abstractions.

Implementation principles:

- Separate presentation from application logic.
- Reuse existing application state and configuration.
- Prefer lightweight and reusable rendering functions.
- Compose status segments dynamically.
- Centralize visibility filtering and separator handling.
- Minimize unnecessary redraws.
- Avoid flickering and cursor-position instability during streaming.
- Avoid unnecessary dependencies.
- Make rendering components independently testable.
- Avoid unrelated refactoring.
- Do not modify agent execution, provider behavior, automatic review, remote functionality, interactive behavior, token accounting, context estimation, or step counting.

## 13. Testing

Add or update tests covering:

- Prompt, steer, and queue modes.
- Capability indicator state combinations.
- Capability configuration changes during execution.
- All eight independently configurable status visibility fields.
- Representative combinations and, where practical, all 256 visibility combinations.
- Hidden fields consuming zero display width.
- Absence of orphaned separators and empty placeholders.
- Independent model and thinking level visibility.
- Execution state transitions.
- Interactive mode versus waiting for user input.
- Multiline input.
- Terminal resizing.
- Narrow terminal widths.
- Long model names and workspace paths.
- Unicode display-width calculations.
- Context capacity formatting.
- Execution step formatting.
- Input, output, and total token formatting.
- Responsive status field visibility.
- Restoration of permitted fields after terminal resizing.
- Existing light, dark, and custom themes.
- Theme switching behavior where supported.
- Backward compatibility with existing theme configurations.
- Existing keyboard shortcuts.
- Streaming output and cursor positioning.
- ASCII and limited-color fallbacks.

Ensure existing tests continue to pass.

Prefer parameterized tests for visibility combinations rather than duplicating test logic.

## 14. Acceptance Criteria

The redesigned interface must:

- Feel modern, clean, and professional.
- Establish a clear visual hierarchy.
- Reduce visual noise without sacrificing functionality.
- Preserve all existing status information.
- Respect every existing status visibility setting.
- Dynamically reclaim space occupied by hidden fields.
- Fully integrate with the existing theme system.
- Introduce no hardcoded colors in rendering components.
- Remain compatible with existing custom themes.
- Make the current input mode immediately recognizable.
- Clearly distinguish enabled capabilities from execution activity.
- Maintain stable rendering during agent execution.
- Remain readable across different terminal sizes.
- Preserve existing QCODE behavior, configuration, and keyboard shortcuts.
- Introduce no noticeable performance regression.

Before implementation, inspect the current rendering architecture, status visibility configuration, and theme system.

Determine the smallest set of changes required to accomplish this redesign. Then implement the changes and validate them against the existing test suite.

The interface should feel like a professional terminal-native application, not a graphical application forced into a terminal.
