<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/qcode-dark.png">
    <source media="(prefers-color-scheme: light)" srcset="docs/assets/qcode-light.png">
    <img alt="qcode" src="docs/assets/qcode-light.png" width="480">
  </picture>
</p>

<p align="center">
  <a href="https://go.dev/"><img src="https://img.shields.io/badge/Go-1.25+-00ADD8?style=flat&amp;logo=go" alt="Go Version"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-MIT-blue.svg" alt="License"></a>
  <img src="https://img.shields.io/badge/build-passing-brightgreen" alt="Build Status">
</p>

<p align="center">
  <a href="https://ko-fi.com/gigoliao"><img src="https://img.shields.io/badge/Sponsor-Ko--fi-FF5E5B?style=for-the-badge&amp;logo=kofi&amp;logoColor=white" alt="Support me on Ko-fi"></a> (Outside Taiwan)
  <a href="https://portaly.cc/wowgigo/support"><img src="https://img.shields.io/badge/%E2%99%A5%20Sponsor-Portaly-14B8A6?style=for-the-badge" alt="Sponsor via Portaly"></a> (Taiwan Only)
</p>

> Your terminal's second brain — fast, private, and everywhere you are.

qcode is a keyboard-first AI coding assistant that lives in your terminal. One static binary, zero runtime to install, streaming answers, and your choice of model — from a local Ollama to hosted APIs to your ChatGPT subscription.

## 🎬 Demo

![qcode demo: an offline tour of pinned prompts, todo checklist, steering, queues, diffs, and themes](docs/assets/demo.gif)

## ✨ Why qcode?

### 🪶 Small footprint, stays out of the way
One static binary (~16 MB, `CGO_ENABLED=0`, stdlib networking only). No Electron, no daemon, no Python env to babysit. It starts instantly, streams as it thinks, and keeps your scrollback intact. Details: [Building](docs/build.md).

### 📱 Your terminal, from your phone
Run `/remote` and steer the *same* live agents from a browser — queues, approvals, todo progress included. Pick **Pure Web** on a trusted LAN, **Tailscale** for your tailnet over HTTPS, or open QR login links that expire in minutes. Walk away from your desk without abandoning the run. Details: [Browser control](docs/remote-control.md).

### 💻 Native builds for every machine
Separate static binaries per platform — Linux, macOS, Windows (`amd64`/`arm64`) plus FreeBSD (`amd64`). ARM builds happily run on Pi-class boards and small servers. Self-updates with `qcode update`. Details: [Building](docs/build.md).

### 🔌 Bring any model, switch mid-thought
Ollama for local inference, [Ollama Cloud](docs/providers.md#ollama-cloud) without a local daemon, OpenAI-compatible endpoints, native Gemini, OpenCode Go (Claude, GPT, Grok, Qwen and more), or ChatGPT via OAuth — plus named instances like `[providers.ollama-lab]` for that second server. Swap with `/provider` without restarting; each tab keeps its own model. Details: [Providers](docs/providers.md).

### 🔒 Let it run shell — without letting it roam
Opt-in Linux sandbox (bubblewrap): fresh namespace per command, no network by default, hidden home, read-only root, approved directories only. Keys and configs stay outside the sandbox. Details: [Trust Model](docs/trust-model.md).

### ✅ Ships with a second pair of eyes
`/autoreview` watches `main` and only speaks up when files actually changed — then reviews, fixes, and re-checks in a dedicated `review` tab (`AR` badge). Read-only answers never trigger it; `[skip review]` opts out; `/autoreview runs <n>` caps the passes per change (default 3). Details: [Interface](docs/interface.md).

### And the rest just fades into the background
- **Up to 20 tabs** — one `main`, many helpers, zero context-switching pain.
- **Steer with Enter, queue with Tab** — interrupt gracefully, line up what's next.
- **Plan mode** — look before it leaps; read-only recon, then explicit `act` in a fresh context.
- **Todo panel (`Alt+T`)** — quiet checklist that proves progress happened.
- **It asks before it guesses** — up to 3 sharp questions instead of broad searches.
- **It remembers** — skills and MCP servers travel with you.
- **It redacts** — keys and card numbers never make it to disk or screen.
- **It counts** — live context/token meter, themes that match your terminal, sessions you can resume, rename, and pin in this workspace (`/resume`) or any workspace (`/sessions`).

## 🚀 Quick Start

```sh
# Build from source (requires Go 1.25+)
make build
./bin/qcode

# Or grab a release binary, then:
qcode setup   # 2-minute wizard: provider, keys, model
qcode         # start coding
qcode prompt "explain this repository"  # one-shot
```

No setup patience? Take the offline tour: `qcode --demo`. Full flags, env vars, and one-shot mode live in [Command line](docs/cli.md); provider walkthroughs in [Providers](docs/providers.md).

## 📖 Documentation

Start with the [documentation index](docs/README.md) or the illustrated [user manual (PDF)](docs/manual/qcode-user-manual.pdf).

- **Use qcode** — [Command line](docs/cli.md), [terminal interface](docs/interface.md), [providers](docs/providers.md), [configuration](docs/configuration.md), and [privacy](docs/privacy.md)
- **Understand the system** — [Follow a request](docs/architecture.md) or [find code and tests by symptom](docs/code-map.md)
- **Change the implementation** — [Provider maintenance](docs/extending-providers.md), [skill specification](docs/skill-spec.md), and [build and release](docs/build.md)
- **Investigate a regression** — [Past failures, design decisions, and benchmark results](docs/history/README.md)

## 🔧 Configuration

Prefer `qcode setup` over hand-editing files. When you do edit, see [Configuration](docs/configuration.md) for locations, precedence, named instances, MCP servers, and every knob — with [`config.toml.example`](config.toml.example) as the template and `qcode config check` as the validator.

## 🤝 Contributing

Contributions are welcome! Use the [maintainer code map](docs/code-map.md) to find the implementation and tests for a specific behavior.

## 📄 License

This project is licensed under the MIT License - see the [LICENSE](LICENSE) file for details.

## 🙏 Acknowledgments

- Inspired by [Pi](https://github.com/earendil-works/pi)
- Built with Go and standard library networking
- Enjoying qcode? Type `/coffee` in the terminal for a thank-you note with the author's donation links: [Ko-fi](https://ko-fi.com/gigoliao) is for supporters outside Taiwan, and [Portaly](https://portaly.cc/wowgigo/support) is for supporters in Taiwan only.
