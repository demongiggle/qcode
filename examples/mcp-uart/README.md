# Go MCP UART bridge

This example exposes a local UART / COM port to qcode as MCP tools over stdio. qcode launches the bridge as a subprocess; the bridge owns the serial port and the model can send text or raw bytes and read replies. Sandbox, plan, and skill-plan modes do not expose MCP tools, so run qcode in a normal session.

## Build

From the repository root:

```sh
go build -o ./bin/mcp-uart ./examples/mcp-uart
```

On Windows the binary is `mcp-uart.exe`.

## Configure qcode

Add this entry to your qcode configuration (replacing the path with the absolute path to the built binary):

```toml
[mcp_servers.uart]
command = "/absolute/path/to/qcode/bin/mcp-uart"
args = ["--port", "/dev/ttyUSB0", "--baud", "115200"]
```

Windows example (serial adapter enumerated as COM3):

```toml
[mcp_servers.uart]
command = "C:\\tools\\mcp-uart.exe"
args = ["--port", "COM3", "--baud", "115200"]
```

Or skip args and pass the port through the environment:

```toml
[mcp_servers.uart]
command = "/absolute/path/to/qcode/bin/mcp-uart"
env = { UART_PORT = "/dev/ttyACM0", UART_BAUD = "9600" }
```

Run `qcode config check`, then start qcode. If the port cannot be opened, the bridge exits immediately and qcode prints a `WARNING: MCP server "uart": ...` line at startup — that is the first place to look.

Port defaults when nothing is configured: `COM3` on Windows, `/dev/ttyUSB0` on Linux/macOS. Flags win over environment variables: `--port`, `--baud`, `--data-bits`, `--parity` (`none|odd|even|mark|space`), `--stop-bits` (`1|1.5|2`).

## Tools

| Tool | What it does |
| --- | --- |
| `uart_status` | Reports port/baud/format and how many received chunks are buffered. |
| `uart_send_text` | Sends text. Appends LF (or CRLF with `line_ending="crlf"`) unless `newline=false` or the text already ends with a newline. |
| `uart_send_hex` | Sends raw bytes from a hex string, e.g. `010300000001F9`. |
| `uart_recv` | Waits for incoming data (`timeout_ms`, default 1000, max 30000), returns it as hex + quoted text, then stops after ~150 ms of quiet. Empty result means nothing arrived — not an error. |
| `uart_send_recv` | Discards stale buffered output, sends one text line, then waits for the reply. Best for request/response devices, REPLs, and AT modems. |

Receiving is handled by a background reader thread that runs for the life of the process, so unsolicited device output (boot banners, telemetry) is buffered instead of lost, and a slow device cannot leave a read hanging inside a tool call. If devices dribble bytes slower than the 150 ms idle gap, call `uart_recv` repeatedly — leftover chunks stay queued.

## Try it

Ask qcode:

> Use the UART tools: check status, send `AT` and read the reply, then send `PING` and wait for the answer.

With a loopback plug (TX-RX shorted) every send echoes straight back, which is a quick smoke test before connecting real hardware. Note the bridge has exclusive access to the port: close other serial terminals (PuTTY, minicom, another qcode session) while it runs.
