# Models and hardware

**The central design rule: no model is ever named in Go source.** Models are
registry entries. Hardware is a detected profile. Both are data you can edit
without recompiling, because the good local model in six months is not the good
local model today.

---

## 1. Hardware: what actually decides speed

The reference machine is an ordinary laptop: RTX 4060 (8 GB VRAM), 16 GB of
RAM, i7-13650HX. That is where the eval numbers come from. It is a measuring
point, not a design target: a machine with more RAM, VRAM or disk runs bigger
models through the same binary and the same registry.

**Quantisation class dominates everything else.** The same 27B is a 16.5 GB
CPU-bound crawl at Q4 and a 3.5 GB GPU-resident model at ~1 bit per weight.
Never reason about a model from its parameter count alone. For mixture-of-experts
models the count is misleading in the other direction too: a 30B-A3B model
computes with 3B parameters per token, and a runtime that streams experts from
disk (colibri) needs RAM for the active part only, so disk speed joins VRAM and
RAM as a constraint.

Estimates are no substitute for measurement — `froe bench` (planned, not yet
built; see `docs/ROADMAP.md`) is meant to record real numbers per machine.

**Generation speed is not the binding constraint — prefill is.** Agentic coding
is prefill-heavy: reading one 2000-line file is ~25k tokens of context. On a CPU
that is minutes of silence before the first token. This is why
the repo map in `docs/ARCHITECTURE.md` §5 is a core feature rather than a
nicety — on constrained hardware, *what you put in the context window* matters
more than how fast the model generates.

**The two-machine trick.** A bigger machine runs `llama-server` bound to the LAN
(or Tailscale); a smaller one points at it as a remote provider. Same binary,
same config shape, one line changed — and the big model becomes usable from the
weak machine without a single byte leaving the house. This is the highest-value
path available and needs no new code beyond a base URL.

## 2. Machine profiles

The design for `~/.config/froe/machines/<hostname>.toml`. **Not built yet:**
`froe doctor` detects and prints the hardware, but froe does not write or read
this file. Today, roles come from the model registry (§3).

```toml
[hardware]                       # detected, refreshed by `froe doctor`
gpu     = "NVIDIA GeForce RTX 4060 Laptop GPU"
vram_mb = 8188
ram_mb  = 15615
threads = 20

[roles]                          # which model plays which part, on THIS box
fast  = "qwen2.5-coder:1.5b"     # classification, naming
main  = "qwen4-35b-a3b-llamacpp" # interactive editing
heavy = "remote-workstation"     # multi-file reasoning — delegated

[remote.workstation]
base_url = "http://192.168.1.42:8080/v1"
model    = "<the model that machine serves>"
```

Three roles, not one, so a machine that can hold two models can send short jobs
to a small one. On one 8 GB card that is not worth a second runtime: commit
messages go to the default model, through the `commit` role.

## 3. Model registry

`config/models.toml` ships defaults; `~/.config/froe/models.toml` overlays your
own. Adding a model that does not exist yet is an edit to a text file.

```toml
[[model]]
id            = "qwen4-35b-a3b-llamacpp"
runtime_id    = "qwen4-35b-a3b"      # the name llama-server serves it under
runtime       = "llamacpp"
path          = "~/models/Qwen4-35B-A3B-UD-Q3_K_XL/Qwen4-35B-A3B-UD-Q3_K_XL-00001-of-00002.gguf"
start_args    = ["--load-mode", "mmap", "--lazy-mode", "on", "--reasoning-effort", "low", "--top-p", "0.95", "--top-k", "20", "--min-p", "0"]
thinking_budget_tokens = 512         # caps the thinking before an answer
params_b      = 35                   # 3B active per token
quant         = "UD-Q3_K_XL"
size_gb       = 19.4                 # RAM + VRAM; the n-gram table adds 11.5 GB of disk
ctx_max       = 1048576
tool_strategy = "native"             # native | grammar | react
effort        = "low"                # the level start_args asks for
efforts       = [                    # what /effort offers in the chat; also off and xhigh
  { name = "low",  thinking_budget_tokens = 512,  extra = { chat_template_kwargs = { reasoning_effort = "low" } } },
  { name = "high", thinking_budget_tokens = 2048, extra = { chat_template_kwargs = { reasoning_effort = "high" } } },
]
roles         = ["default", "main", "quick", "careful", "commit"]
```

`froe doctor` cross-references the registry against detected hardware and tells
you plainly which models will fly, which will crawl, and which will not load —
rather than letting you discover it during a task.

## 4. Router

Maps task kind → role → model, per machine:

| Task | Role | Rationale |
|---|---|---|
| commit message | `commit` | The default model: already loaded, and a 1.5B wrote poor messages |
| branch name, classify | `fast` | Small model is sufficient and instant |
| single-file edit, explain, review | `main` | Needs code competence, bounded context |
| multi-file refactor, architecture, debugging | `heavy` | Needs real reasoning; worth the latency or the hop |

Always overridable: `froe --model <id>`, or pin per-project in `FROE.md`.
Automatic routing that cannot be overridden is worse than no routing.

**What exists (2026-09-29, updated 2026-11-06):** the editor (`froe rpc`) and
`froe chat` route each task when no model is pinned. `internal/resolve/route.go`
sorts the task into `quick` or `careful` by word patterns and gives the reason;
the `quick` and `careful` roles in `models.toml` name the models, falling back to
`default`. The shipped default, `qwen4-35b-a3b-llamacpp`, holds all of them:
llama-server serves one model, so both routes go to it. When its runtime is
down, froe runs the runtime's `start` command from `runtimes.toml`. Open work is
in `docs/ROADMAP.md`.

## 5. Runtime backends — the decision

Target the **OpenAI-compatible `/v1/chat/completions` shape** as the primary
abstraction. That single adapter covers llama.cpp, Ollama, colibri, vLLM,
Mistral and DeepSeek, and any future runtime following the convention.

| Runtime | Verdict |
|---|---|
| **llama.cpp (`llama-server`)** | **The default (since 2026-11-06).** MIT. Everything else wraps it. `froe-llamacpp` starts it the way froe needs (`--jinja`, one slot, 32K window, `--fit` for the GPU/CPU split). Measured on an 8 GB card with Qwen4-35B-A3B: ~17-22 tok/s generation, 30/30 on the eval in 12m06s. Exposes GBNF grammars (guaranteed-valid tool calls — the single biggest local reliability win), precise `--n-gpu-layers` control, KV-cache quantisation, and speculative decoding. |
| **Ollama** | **Supported and kept working** — already installed, lowest friction, good model management. Two things to hard-code around: `num_ctx` defaults to 4096 and **silently truncates** (this reads as "the model got stupid" when it is actually your context being cut off), and no GBNF exposure, so it falls back to `native` or `react` tool calling |
| **colibri** | **Supported; the default from 2026-11-01 to 2026-11-06.** On an 8 GB card the same model ran about six times slower than on llama.cpp (16/30 in 62m55s), because most experts run on the CPU at ~5 tok/s. Open source (Apache 2.0), pure C, runs on Linux, macOS and Windows. It runs large mixture-of-experts models by keeping the active part in RAM and streaming experts from disk, and reads published GGUFs directly. OpenAI-compatible `/v1` from `coli serve`, with native tool calling on its chat engines. No grammar-constrained sampling (its GBNF support only drafts tokens), so tool calls go through the model's native format. One model per server. See `docs/ROADMAP.md` |
| **Jan.ai** | Same: llama.cpp underneath, GUI-first, thinner ecosystem. Supported by accident, not targeted |
| **llama.cpp forks** | **A runtime is a binary path, not a name.** PrismML's fork is required for Bonsai's `Q1_0_g128` kernels and upstream cannot load that format. Froe must therefore support several llama.cpp builds side by side — each a `[runtime]` entry with its own binary, port and capability flags — rather than assuming one `llama-server` |
| **vLLM** | Server-grade, wants real VRAM. Wrong for a laptop, right if a GPU box ever appears |

```toml
# ~/.config/froe/runtimes.toml — several llama.cpp builds can coexist
[runtime.llamacpp]                  # upstream
binary   = "~/.local/bin/llama-server"
base_url = "http://localhost:8080/v1"
grammar  = true

[runtime.llamacpp-prismml]          # PrismML fork, Q1_0_g128 kernels
binary   = "~/src/prismml-llama.cpp/build/bin/llama-server"
base_url = "http://localhost:8081/v1"
grammar  = "unverified"
```

Build llama.cpp with your GPU's backend (CUDA, Vulkan or Metal); a CPU-only
build is far slower. `docs/SETUP.md` §4 has the CUDA build froe is measured with.

API vendors are the same code path plus a key: Mistral (EU-hosted, EU-governed
— the sane fallback when governance forbids US processing), DeepSeek, OpenAI.
Anthropic needs its own adapter for wire-format reasons only.

## 6. Bench harness

**Planned, not yet built** — see `docs/ROADMAP.md`. Today `eval/run.sh` measures
pass rate and time only.

`froe bench` will run a fixed task set against a model on the current machine and
record real numbers into the session DB: prefill tok/s, generation tok/s,
tool-call validity rate, task completion rate.

This is what makes "find the perfect model" tractable. Public leaderboards
measure benchmarks; this measures *your* model on *your* hardware doing *your*
work. When the next promising 20B drops, the answer to "is it actually better
for me" is one command, and the machine profile updates from evidence rather
than vibes.

## 7. Older measurements: Bonsai-27B

Not the default and not needed to use froe. Kept because other docs refer to
these results.

**`bonsai-27b` — verified 2026-09-11.** A 1.125 bits-per-weight *binary*
quantisation of Qwen3.6-27B by PrismML. Apache 2.0. GGUF at
`prism-ml/Bonsai-27B-gguf`. Binary GGUF is **3.53 GiB** on disk (ternary 6.66 GiB,
vision tower +0.9 GiB); peak memory 5.2 GB at 4K context, 5.6 GB at 10K,
11.6 GB at 100K. 262K context, native OpenAI-style tool calling, vision,
reasons by default with a configurable `thinking_budget_tokens`.

**Measured on an RTX A500 laptop (4 GB VRAM) 2026-09-11**, plain-`Q1_0` build, on a GPU runtime froe no longer supports:
loads in 5.02 s at 4.41 GiB, occupying 3838 of 4096 MiB VRAM — effectively
GPU-resident. Generation is nonetheless **~4.5 tok/s**, well under the ~8–15
estimated here from bandwidth alone, and far under the vendor's 44 tok/s on an
M5 Pro. Residency was never the bottleneck: the RTX A500 is a 64-bit-bus part,
and 1-bit kernels are compute-heavy rather than bandwidth-bound. **Estimating
throughput from footprint does not work** — which is the case for `froe bench`.

**It reasons by default and this is the dominant cost.** An uncapped reply to a
four-line function request spent 504 of 567 tokens thinking: 128.7 s. Capping
with `thinking_budget_tokens = 64` gave the same correct answer in 27.8 s —
**4.6x faster**. `/no_think`, `chat_template_kwargs.enable_thinking` and
`reasoning_effort` were all tested and are ALL ignored; only
`thinking_budget_tokens` works. Any provider adapter must send it.

**The PrismML fork is needed only for the `Q1_0_g128` build**
(`github.com/PrismML-Eng/llama.cpp`, hybrid-attention kernels). A plain `Q1_0`
conversion made with upstream llama.cpp loads on upstream.

**SETTLED 2026-09-11 — the fork is not required.** Upstream llama.cpp
(commit `3bcfeb7`, CPU-only build) loads the plain `Q1_0` Bonsai GGUF and serves
it over `/v1`. Only PrismML's own `Q1_0_g128` build
needs their kernels. Upstream additionally exposes `--reasoning off`, which
genuinely disables Bonsai's reasoning where a budget could only cap it — 129s
versus 14.8s on the same prompt.

Build used (no CUDA toolkit on this machine, and none needed: GBNF is a sampler
feature):

```bash
git clone --depth 1 https://github.com/ggml-org/llama.cpp ~/src/llama.cpp
cmake -B build -DGGML_NATIVE=ON -DLLAMA_CURL=OFF -DCMAKE_BUILD_TYPE=Release
cmake --build build -j 20 --target llama-server
llama-server -m <gguf> --port 8080 -c 4096 --jinja --reasoning off
```

**The CPU-only build is slow**: ~1.3 tok/s generation and roughly 4 tok/s
prefill, against ~5 tok/s on a GPU.
