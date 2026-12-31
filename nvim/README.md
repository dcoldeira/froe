# froe.nvim

A thin Neovim client for the `froe` binary. It speaks newline-delimited
JSON-RPC over stdio — the LSP pattern — so the editor and the terminal share one
implementation, one session store and one set of tools.

**The plugin holds no agent logic.** It says where you are in the code, and shows
what comes back. Everything about models and tools is in the binary
(`docs/ARCHITECTURE.md` §8).

## Install

The binary must be on `$PATH`:

```bash
go install github.com/dcoldeira/froe/cmd/froe@latest
```

Then with lazy.nvim — put this in your own dotfiles, not in this repo:

```lua
-- ~/.config/nvim/lua/plugins/froe.lua
return {
  "dcoldeira/froe",
  -- the Lua lives in nvim/ inside the repo
  config = function(plugin)
    vim.opt.runtimepath:append(plugin.dir .. "/nvim")
    require("froe").setup({
      cmd = "froe",
      mode = "ask",          -- "ask" | "accept-edits" | "yolo"
      show_reasoning = false,
      -- Optional: what :FroeLaunch runs to bring the model up. Machine-specific.
      -- Optional: froe starts llama-server itself when it is down. This
      -- starts it ahead of time; froe-llamacpp returns once the model answers
      -- and does nothing if it is already serving (docs/SETUP.md §4).
      launch = { "froe-llamacpp", "--background",
        "--model", vim.fn.expand("~/models/Qwen4-35B-A3B-UD-Q3_K_XL/Qwen4-35B-A3B-UD-Q3_K_XL-00001-of-00002.gguf"),
        "--", "--load-mode", "mmap", "--lazy-mode", "on", "--reasoning-effort", "low",
        "--top-p", "0.95", "--top-k", "20", "--min-p", "0", },
    })
  end,
}
```

For a local checkout, swap the spec for `dir = "~/development/froe"`. After
rebuilding the binary, run `:FroeRestart` so the plugin starts the new one.

## Using it

1. Open Neovim in the project: `cd your-project && nvim .`
2. Nothing to load by hand: with no `model` set, froe routes each task to a
   quick or a careful model and loads it itself, when the runtime has a `load`
   command in `runtimes.toml`. The log shows which class, which model
   and why, e.g. `⇢ careful → <model> (it asks for a count ...)`. To use one
   model for everything, `:FroeModel <id>`; `:FroeModel auto` goes back.
   `<leader>dl` (`:FroeLaunch`) still runs your `launch` command, if set.
3. Ask from the code, in one of three ways. The code keeps the whole screen:
   while froe works there is a note in the bottom right corner, and the answer
   pops up by the cursor.

**Ask.** `<leader>dd`, and type the question. froe is told the file, the line and
the code around it, saved or not, so "this" and "here" work. Select lines first
to ask about exactly those.

**Write it as a comment.** Start a comment with `froe:` in the language's own
style, put the cursor on it and press `<leader>dx`:

```dart
// froe: add a main that multiplies 3 by 4
// and prints the result
```

`# froe:`, `-- froe:`, `/* froe: ... */` and `<!-- froe: ... -->` work the same.
Nothing happens until you press the key. When the change is made the comment is
taken out, but it stays in the session, so "now make it take arguments" works. If
you decline the change, the comment stays.

**Improve a sketch.** Select rough code and press `<leader>di`. Enter is enough,
or say how.

**The answer** closes when the cursor moves on. `<leader>da` brings it back as
often as you like, and pressed again steps into it, to scroll or copy; `q`
closes it. `<leader>dh` lists what you asked before, and `<leader>do` opens the
log of the whole session.

froe saves the file before it starts, because it edits what is on disk.

**Long prompts: copy, then `<leader>dc`.** Neovim keeps only the first line of
a multi-line paste into the command line, so a prompt that wrapped when you
copied it reaches froe cut short, silently. `:FroePaste` (`<leader>dc`) reads the clipboard
instead and joins the lines.

**One task at a time.** A second `:Froe` while one runs is refused; `<leader>ds`
stops the current one.

## Commands

| Command | Does |
|---|---|
| `:Froe <task>` | run a task, told where the cursor is |
| `:FroeAsk` | ask in a small box; with a range, about those lines |
| `:FroeDo` | carry out the `froe:` comment at the cursor |
| `:FroeImprove` | turn the selected sketch into working code |
| `:FroeAnswer` | show the last answer again, or step into it |
| `:FroeHistory` | show an earlier answer of this session |
| `:FroeResume` | go on from the project's last session |
| `:FroeVisual <task>` | run a task scoped to the visual selection |
| `:FroePaste` | run the task on the system clipboard, lines joined |
| `:FroeStop` | cancel the running task |
| `:FroeOpen` / `:FroeClose` | show or hide the log |
| `:FroeClear` | clear the log |
| `:FroeLaunch` | bring the model runtime up (runs `launch` from your config) |
| `:FroeModel [id]` | show the model, pin another registry id, or `auto` to route per task (restarts the backend) |
| `:FroeRestart` | restart the backing process, e.g. after rebuilding `froe` |

Default keymaps (disable with `keys = false`):

- `<leader>dd` — ask about here (normal), about the selection (visual)
- `<leader>dx` — do the `froe:` comment
- `<leader>di` — improve the sketch (visual)
- `<leader>da` — the answer again; `<leader>dh` — earlier answers
- `<leader>dc` — task from the clipboard (not `dp`: LazyVim/snacks use it for the profiler)
- `<leader>dl` — launch the model runtime
- `<leader>ds` — stop
- `<leader>do` — open or close the log

## Approvals

Before froe edits a file or runs a command, a pop-up shows the change or the
command: `y` allows it, `n` or Esc declines, `w` declines and
lets you say what froe should do instead, `a` allows that tool from now on.
Enter is not an answer. The Go side genuinely blocks on it.

`mode = "accept-edits"` auto-approves file edits but still asks before shell
commands. `mode = "yolo"` approves everything the hard denylist has not already
refused.

## What it shares with the CLI

Sessions, project memory and the repo map are the same store, so a conversation
started in the terminal is visible to `froe sessions`, and a fact learned in
Neovim is remembered on the command line.

## Tests

```bash
nvim --headless -u NONE -l nvim/tests/run.lua
```
