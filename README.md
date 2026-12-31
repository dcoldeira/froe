<p align="center">
  <img src="assets/froe.svg" width="132" alt="">
</p>

<h1 align="center">froe</h1>

<p align="center">
  <em>A local-first coding agent that keeps the developer in control.<br>
  Terminal and Neovim, Qwen4-35B-A3B on an 8 GB GPU with llama.cpp. It works with the network down.</em>
</p>

<p align="center">
  <a href="#install">Install</a> ·
  <a href="#using-it">Using it</a> ·
  <a href="#plain-code-checks-the-model">Checking the model</a> ·
  <a href="#evaluation">Evaluation</a> ·
  <a href="docs/ARCHITECTURE.md">Architecture</a>
</p>

---

Froe reads, edits and runs code in your project, the way a hosted coding agent
does, but the model runs on your own hardware: Qwen4-35B-A3B on
[llama.cpp](https://github.com/ggml-org/llama.cpp) by default, both open. Plain Go code
checks the model's work wherever it can, and every edit, command and web search
waits for your approval.

## What it is for

Froe is a hand tool, not an autopilot. It is for developers who want help with
their code and still want to understand it.

- **You stay the author.** Froe helps you find your way around code, explains it,
  and proposes small changes as diffs you read before they happen. Code that only
  an AI can still follow is code you no longer own.
- **It works when the cloud does not.** An outage, a cyber attack, a blocked
  account or no connection at all: the model, the runtime and froe are on your
  machine. Only web search needs the network.
- **It is not a vibe-coding tool.** If you want whole features written while you
  look away, the hosted agents do that better.

It was made to help develop [QRL](https://github.com/entangledcode/qrl), a
relations-first quantum programming language, and that is still where it earns
its keep.

<p align="center">
  <img src="assets/froe-session.png" alt="A froe session: asked to fix a panic in Average, the model reads calc.go and its test, then proposes a three-line guard as a diff that waits for approval: yes, no, why not, or always.">
</p>

- **Your code stays on your machine.** Froe is MIT, every runtime it ships with
  is open source, and nothing local falls back to a hosted model unless you say so.
- **Plain code checks the model.** After the model answers, deterministic Go
  verifies what it can, and the model never writes a git command.
- **Measured on an ordinary laptop.** On an 8 GB GPU with 16 GB of RAM, all
  30 runs of the ten small eval tasks pass, in about 12 minutes, and 9 of 12 runs
  on real changes to froe itself. [The numbers](#evaluation).
- **No model is compiled in.** The best local model changes every few months, so
  models are registry entries, hardware is detected, and `froe doctor` reports
  what a machine can actually run.
- **One binary, two clients.** The terminal and Neovim share one agent, one
  permission gate and one session store.

The name fits the idea. A froe is a riving tool: you set the blade on the end
grain and strike it, and the wood splits along its own grain. The tool supplies
the edge; you decide where the stroke lands.

## Install

You need Linux, Go, a GPU with 8 GB or more, and about 31 GB of disk for the
default model.

```bash
gh repo clone dcoldeira/froe && cd froe
make install              # froe and froe-llamacpp → ~/.local/bin
froe doctor               # what this machine can run
```

Or without Go: download the archive from
[Releases](https://github.com/dcoldeira/froe/releases) (Linux, x86-64) and put
`froe` and `froe-llamacpp` from it in `~/.local/bin`. The Neovim plugin is in
its `nvim/` directory.

Then build llama.cpp and download the default model, Qwen4-35B-A3B
(UD-Q3_K_XL, 30.9 GB) to `~/models/`. [`docs/SETUP.md`](docs/SETUP.md) has both steps,
and the Neovim plugin. You don't start the model yourself: when llama-server is
down, froe starts it before the first request.

Qwen4-35B-A3B is a mixture-of-experts model with 3B of its 35B parameters
active per token, so it runs on an 8 GB card with the rest of the experts on
the CPU and 11.5 GB of n-gram table read from the SSD. `froe-llamacpp` runs it with one slot (each turn reads only
what is new), the model's own chat template for native tool calls, and a 32K
window.

Froe speaks OpenAI-compatible `/v1/chat/completions`, so Ollama, vLLM and
[colibri](https://github.com/JustVugg/colibri) work through the same adapter.
Mistral and Anthropic adapters exist for when local hardware can't fit the job.

⚠ Ollama's `num_ctx` defaults to 4096 and **silently truncates** everything past it.

## Using it

Run `froe` in any project directory to start a session. It keeps its memory of
the project between sessions, and it can search the web. It reads the text of
PDFs inside the project, by page range if you ask (needs `pdftotext`:
`sudo apt install poppler-utils`); not their figures, and not scans.

```bash
cd ~/my-project
froe                          # interactive session (also: froe chat)
```

In a session, `/effort high` makes the model think longer before it answers
(`off`, `low`, `high`, `xhigh`; `low` is the default and the one the eval
numbers are for), and `/help` lists the other commands. When froe asks to do
something you do not want, press `w` to say what it should do instead; in
`froe do`, type it as the answer.

From Neovim, over JSON-RPC to the same binary:

```vim
:Froe fix the null guard in this function
```

Commands, keymaps and a short how-to: [`nvim/README.md`](nvim/README.md).

Some jobs are small enough that an open-ended session only wastes time. Each of
these does one job with a fresh context and the smallest turn budget that fits,
then hands control back:

```bash
froe locate "<issue text>"    # WHERE in the code does this live? (read-only)
froe commit -a -m "…" -p      # staged diff → message → commit → push
froe ask "<question>"         # one question, one answer, no tools
froe do "<task>"              # one task, the full agent loop, then exit
froe map                      # the project map the model is given
froe memory                   # durable facts about this project
froe sessions                 # list or replay past conversations
froe reports                  # runs froe gave up on, and what happened in them
froe fix <report>             # experimental, for work on froe itself: propose a change after such a run
```

When froe stops a run because it repeats itself or is out of turns, it saves a
report: the task, why it stopped, and each step. Reports are plain Markdown files
in `~/.local/share/froe/reports`. They quote your code, only your user can read
them, and froe never sends them anywhere.

`froe fix <report>`, run in a checkout of froe's own source, lets froe look for
its own part in that run and propose a change on a new branch. It asks before every
edit and command, runs the tests, and commits nothing. It is experimental: its
proposals have not been good enough to keep so far ([roadmap](docs/ROADMAP.md)).

## Plain code checks the model

The biggest gain did not come from a larger window or a better prompt. It came
from **deterministic Go that checks the model's answer once it has finished**.

`froe locate` re-runs the model's own successful searches inside the files it
cited, and reports the lines it missed. That costs no turns and no tokens, and
most of `locate`'s reliability came from it rather than from anything the model
was told. Measured on a fixture built at the real thing's difficulty — 405 Python
files, an 1876-line target, four decoys that all match the obvious glob
(September 2026, on Bonsai-27B, before Qwen4 became the default):

| | pass rate (3 repeats) | median turns |
|---|---|---|
| baseline | 0/3 | 6 |
| + relaxed separators in the verification sweep | 1/3 | 6 |
| + searches derived from the report's own quoted phrases | 2/3 | 6 |
| + **searching the project before turn 1** | **3/3** | **4** |

For `froe commit`, the model is only ever asked for *message text*, never for
commands. Every git call is fixed Go with a fixed argv and no shell.

## Design in one paragraph

A single static Go binary (~13k lines) holds the agent loop, the tool
implementations and the provider adapters. Tool calls are produced three
different ways — GBNF grammar, native tool-calling, or a ReAct text protocol —
because which one works is a property of the *model*, not a global default. A
~580-line Lua plugin drives the same binary from Neovim over JSON-RPC on stdio,
the LSP pattern, so the editor and the terminal share one implementation.

- [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) — how the pieces fit
- [`docs/MODELS.md`](docs/MODELS.md) — the registry, hardware profiles, runtimes
- [`docs/SETUP.md`](docs/SETUP.md) — bare machine to working install
- [`docs/ROADMAP.md`](docs/ROADMAP.md) — open work, each item from an observed problem
- [`docs/DECISIONS.md`](docs/DECISIONS.md) — the design decisions and where each is enforced
- [`TESTING.md`](TESTING.md) — unit tests, the switched-off rule, eval hygiene

## Evaluation

`eval/` holds fifteen tasks, each scored as a **pass rate over repeats** against
a time bar per run: 120 s, or 300 s for the five on a real codebase. Variance between identical runs of an agent is large enough
to swamp the effect of a real fix, so one run cannot tell you whether a change
helped.

```bash
bash eval/run.sh            # all tasks
ONLY=01-fix-panic bash eval/run.sh
```

Qwen4-35B-A3B (the default model, thinking effort low) on llama.cpp, on a laptop
with an 8 GB RTX 4060 and 16 GB of RAM, 3 runs per task:

| Tasks | Score | Suite time |
|---|---|---|
| 01-10, small tasks | **30/30** | 12m06s |
| 11-14, real changes to froe itself | **9/12** | 35m05s |

Ten small tasks are a floor, not proof of the same rate on real work; 11-14 are
closer to that. Qwen4 generates ~17-22 tokens a second here. Every run, the
failure modes, and the models and runtimes measured before this one:
[`eval/README.md`](eval/README.md).

## Status, honestly

Public since 2026-09-23. Linux is where it is used and measured. It builds for
macOS and Windows, but neither has been run end to end; on Windows, use WSL2
for now.

In daily use: `froe commit` drives the releases of
[QRL](https://github.com/entangledcode/qrl), the project it was made for, and
[Bell](https://bell.entangledcode.dev), and froe is used on its own code.

llama.cpp is the default runtime. colibri stays supported, and two fixes found
while building froe around it are merged upstream
([#2535](https://github.com/JustVugg/colibri/pull/2535),
[#2537](https://github.com/JustVugg/colibri/pull/2537)). Open work is in
[`docs/ROADMAP.md`](docs/ROADMAP.md).

**Not claimed:** this is not a replacement for a frontier-model coding agent, and
it is not trying to be. It is what local open models can honestly do on the
machine in front of you, plus a lot of deterministic Go making sure the model did
not quietly get it wrong.

## Licence

MIT — see [`LICENSE`](LICENSE). Contributions are covered by [`CLA.md`](CLA.md);
sign it before a pull request can be merged.
