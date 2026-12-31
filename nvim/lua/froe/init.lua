-- froe.nvim — a thin client for the froe binary.
--
-- Everything the agent does happens in Go. This file wires commands to RPC
-- calls and pipes events into a buffer. If it starts growing logic, that logic
-- belongs in the binary (ARCHITECTURE §8).

local rpc = require("froe.rpc")
local ui = require("froe.ui")
local popup = require("froe.popup")
local instruct = require("froe.instruct")

local M = {}

M.config = {
  cmd = "froe",
  -- Empty routes each task: froe picks a quick or a careful model per task
  -- and loads it. A model id pins that model for every task. :FroeModel
  -- switches between the two ("" is spelled :FroeModel auto).
  model = "",
  -- "ask" prompts for every mutating call, "accept-edits" auto-approves edits
  -- but still asks before shell commands, "yolo" approves everything the hard
  -- denylist has not already refused.
  mode = "ask",
  show_reasoning = false,
  keys = true,
  -- Command that brings the model runtime up, as a list e.g.
  -- {"froe-llamacpp", "--background", "--model",
  --  vim.fn.expand("~/models/model.gguf")}.
  -- Machine-specific (model file, port), so it belongs in your own config,
  -- not a default here. Optional: froe starts the default runtime itself
  -- when it is down. Empty disables :FroeLaunch.
  launch = {},
}

local client = nil
local busy = false
local edited = false -- the current run has changed a file
local resume = false -- the next run goes on from the project's last session

-- What was asked in this Neovim and what came back, newest last. The model has
-- its own copy: the session's history in the Go binary.
local asked = {}

local function notify(msg, level)
  vim.notify("froe: " .. msg, level or vim.log.levels.INFO)
end

--- Ask the user to approve a mutating tool call. The Go side is blocked here,
--- so this must always answer.
local function approve(params)
  local prompt = params.summary or params.tool or "run a tool"
  if params.detail and params.detail ~= "" then
    ui.line("")
    ui.line("  " .. prompt)
    local is_edit = params.tool == "edit_file"
    for _, l in ipairs(vim.split(params.detail, "\n", { plain = true })) do
      ui.line("  │ " .. l)
      -- An edit's added and removed lines in the diff colours, as in the terminal.
      if is_edit and l:sub(1, 2) == "+ " then
        ui.highlight_last("DiffAdd")
      elseif is_edit and l:sub(1, 2) == "- " then
        ui.highlight_last("DiffDelete")
      end
    end
  end
  popup.note(nil)
  return popup.approve(prompt, params.detail or "", params.tool == "edit_file")
end

local function on_event(p)
  if p.kind == "route" then
    -- Stop the spinner first: it rewrites the last line on every tick, and
    -- overwrote this one on 2026-09-29 (the route never showed in the split).
    ui.spinner_stop()
    ui.line("  ⇢ " .. (p.text or ""))
    ui.spinner_start()
  elseif p.kind == "turn" then
    ui.spinner_stop()
    ui.line("")
    ui.line("── turn " .. (p.turn or "?"))
    -- Still waiting on the model: keep showing that time is passing.
    ui.spinner_start()
  elseif p.kind == "text" then
    ui.spinner_stop()
    ui.stream(p.text or "")
  elseif p.kind == "reasoning" then
    if M.config.show_reasoning then
      ui.stream(p.text or "")
    else
      ui.spinner_start()
    end
  elseif p.kind == "tool" then
    ui.spinner_stop()
    -- One line, like the terminal: an edit's arguments are the whole old and
    -- new text, which the approval shows properly as a diff.
    ui.line(ui.clip("  ▸ " .. (p.tool or "") .. " " .. (p.args or ""):gsub("\n", " ")))
    ui.doing(M._what(p.tool or "", p.args or ""))
  elseif p.kind == "tool_result" then
    local first = vim.split(p.result or "", "\n", { plain = true })[1] or ""
    ui.line("    " .. first:sub(1, 120))
    if (p.tool == "edit_file" or p.tool == "write_file") and first:sub(1, 6) ~= "error:" then
      edited = true
    end
  elseif p.kind == "denied" then
    ui.line("    declined" .. ((p.text or "") ~= "" and ": " .. p.text or ""))
  elseif p.kind == "error" then
    ui.spinner_stop()
    ui.line("  error: " .. (p.text or ""))
  elseif p.kind == "report" then
    ui.spinner_stop()
    ui.line("  report: " .. (p.text or ""))
  end
end

--- A tool call in a few words, for the corner note.
function M._what(tool, args)
  local ok, a = pcall(vim.json.decode, args)
  a = ok and type(a) == "table" and a or {}
  local path = a.path and vim.fn.fnamemodify(a.path, ":t")
  if tool == "read_file" then return "reading " .. (path or "a file") end
  if tool == "edit_file" or tool == "write_file" then return "writing " .. (path or "a file") end
  if tool == "bash" then return "running " .. (a.command or "a command") end
  if tool == "grep" or tool == "glob" then return "searching " .. (a.pattern or "") end
  return tool
end

--- Start the binary and handshake, if not already running.
local function ensure_client(cb)
  if client and client:running() then return cb(true) end

  local c, err = rpc.start(M.config.cmd, on_event, approve)
  if not c then
    notify(err or "could not start", vim.log.levels.ERROR)
    return cb(false)
  end
  client = c
  client:request("initialize", { root = vim.fn.getcwd(), model = M.config.model }, function(result, rerr)
    if rerr then
      notify("initialize failed: " .. (rerr.message or "?"), vim.log.levels.ERROR)
      return cb(false)
    end
    if result.routing then
      ui.line(("→ routing per task, starting on %s via %s (%s tools)"):format(
        result.model, result.runtime, #result.tools))
    else
      ui.line(("→ %s via %s (%s tools, %s strategy)"):format(
        result.model, result.runtime, #result.tools, result.strategy))
    end
    cb(true)
  end)
end

--- Where the user is: the file, the line, and the code around it as it is in the
--- editor, saved or not.
local function here()
  if vim.bo.buftype ~= "" then return {} end
  local line, count = vim.fn.line("."), vim.api.nvim_buf_line_count(0)
  local first, last = math.max(1, line - 30), math.min(count, line + 30)
  return {
    file = vim.fn.expand("%:."), cursor = line, start_line = first, end_line = last,
    around = table.concat(vim.api.nvim_buf_get_lines(0, first - 1, last, false), "\n"),
  }
end

--- froe edits files, so what is on screen has to be on disk first. Otherwise
--- its change and the unsaved one would be two versions of the file.
local function save()
  if vim.bo.modified and vim.bo.buftype == "" and vim.fn.expand("%") ~= "" then
    vim.cmd("silent update")
  end
end

--- Bring a buffer up to date with what froe wrote. False when the user has typed
--- in it meanwhile: then there are two versions, and choosing is up to them.
---
--- Not left to :checktime, which goes by the file's time and can miss a change
--- made right after our own save. Saving after that would undo froe's work.
local function reload(buf)
  if not vim.api.nvim_buf_is_valid(buf) or vim.api.nvim_buf_get_name(buf) == "" or vim.bo[buf].buftype ~= "" then
    return true
  end
  local ok, disk = pcall(vim.fn.readfile, vim.api.nvim_buf_get_name(buf))
  if not ok or vim.deep_equal(disk, vim.api.nvim_buf_get_lines(buf, 0, -1, false)) then return true end
  if vim.bo[buf].modified then return false end
  vim.api.nvim_buf_call(buf, function()
    local view = vim.fn.winsaveview()
    vim.cmd("silent edit!")
    vim.fn.winrestview(view)
  end)
  return true
end

local function show(entry)
  popup.show_answer(entry.answer, entry.title)
end

--- The run is over: say so where the user is now. An answer pops up by the
--- cursor, unless they are typing or somewhere else, and then a note does.
local function finish(entry, buf)
  table.insert(asked, entry)
  if vim.api.nvim_get_current_buf() == buf and vim.fn.mode() == "n" then
    show(entry)
  else
    popup.flash("froe: done - <leader>da shows the answer")
  end
end

--- Run a task. place is where it is about: here(), or a selection {text, file,
--- start_line, end_line}. opts.title names it in the pop-ups and opts.done is
--- called when it ends well.
function M.run(task, place, opts)
  opts = opts or {}
  if busy then
    return notify("already running — :FroeStop to cancel", vim.log.levels.WARN)
  end
  place = place or here()
  local buf = vim.api.nvim_get_current_buf()
  local title = opts.title or task
  busy, edited = true, false
  ui.run_started()

  ensure_client(function(ok)
    if not ok then
      busy = false
      return ui.run_ended()
    end
    ui.line("")
    ui.line("❯ " .. title .. (place.file and place.file ~= "" and ("  (%s:%d)"):format(place.file, place.cursor or place.start_line) or ""))

    local params = {
      task = task, mode = M.config.mode, resume = resume or nil,
      file = place.file, selection = place.text, around = place.around, cursor = place.cursor,
      start_line = place.start_line, end_line = place.end_line,
    }

    -- Start the indicator immediately, not on the first reasoning event.
    -- The dead time is BEFORE any event arrives: model load and prefill emit
    -- nothing, so a spinner keyed on reasoning leaves the screen looking frozen
    -- for exactly the stretch the user most needs to see is alive. Measured:
    -- 58s for a greeting, of which the first ~50 produced no output at all.
    ui.spinner_start()

    client:request("run", params, function(result, err)
      busy, resume = false, false
      ui.spinner_stop()
      ui.flush()
      ui.run_ended()
      -- Files may have changed underneath open buffers, also when it failed.
      local current = true
      if edited then current = reload(buf) end
      if current then
        vim.cmd("silent! checktime")
      else
        notify("you typed in this file while froe changed it. :e! takes froe's version, :w! keeps yours",
          vim.log.levels.WARN)
      end
      if err then
        if err.code == -32800 then
          ui.line("  cancelled")
          return popup.flash("froe: cancelled")
        end
        ui.line("  error: " .. (err.message or "?"))
        return finish({ title = title, answer = "**It did not finish:** " .. (err.message or "?")
          .. "\n\n`<leader>do` shows what it did." }, buf)
      end
      ui.line(("  %d turns · %d tool calls · %d tokens · %.1fs"):format(
        result.turns or 0, result.tool_calls or 0, result.tokens or 0,
        (result.elapsed_ms or 0) / 1000))
      if opts.done then opts.done(edited and current) end
      finish({ title = title, answer = result.answer ~= "" and result.answer or "Done." }, buf)
    end)
  end)
end

--- Read the last visual selection.
local function visual_selection()
  local sl = vim.fn.line("'<")
  local el = vim.fn.line("'>")
  if sl == 0 or el == 0 then return nil end
  local lines = vim.api.nvim_buf_get_lines(0, sl - 1, el, false)
  if #lines == 0 then return nil end
  return {
    text = table.concat(lines, "\n"),
    file = vim.fn.expand("%:."),
    start_line = sl,
    end_line = el,
  }
end

--- Ask about the place the cursor is at, or about a selection.
function M.ask(selection)
  local place = selection or here()
  local about = selection and ("lines %d-%d"):format(selection.start_line, selection.end_line) or "here"
  vim.ui.input({ prompt = "froe, " .. about .. ": " }, function(task)
    if not task or vim.trim(task) == "" then return end
    save()
    M.run(task, place)
  end)
end

--- Turn a selected sketch into working code.
function M.improve(selection)
  vim.ui.input({ prompt = "froe, improve this (Enter, or say how): " }, function(how)
    if not how then return end
    save()
    how = vim.trim(how)
    M.run("Change the highlighted code in the file. It is a sketch: keep its idea, its names and its style, and "
      .. "make it correct and complete. Change nothing outside it that this does not need."
      .. (how ~= "" and " In particular: " .. how or ""), selection,
      { title = "improve: " .. (how ~= "" and how or "the sketch") })
  end)
end

--- Carry out the "froe:" comment at the cursor, then take the comment out. It
--- stays in the session, so later requests can refer to it.
function M.instruction()
  local buf = vim.api.nvim_get_current_buf()
  local item, why = instruct.at(vim.api.nvim_buf_get_lines(buf, 0, -1, false), vim.fn.line("."))
  if not item then return notify(why, vim.log.levels.WARN) end
  vim.api.nvim_win_set_cursor(0, { item.first, 0 })
  save()
  M.run(("Carry out this instruction. The user wrote it as a comment on lines %d-%d of the file, where its result "
    .. "belongs:\n\n%s\n\nLeave the comment itself alone: it is taken out for you afterwards."):format(item.first, item.last, item.text),
    nil, { title = item.text:gsub("\n", " "), done = function(changed)
      -- Nothing changed, for example because the edit was declined: the
      -- instruction is still to be done, so it stays.
      if changed and vim.api.nvim_buf_is_valid(buf) and instruct.remove(buf, item) then
        vim.api.nvim_buf_call(buf, function() vim.cmd("silent update") end)
      end
    end })
end

--- Show the last answer again; once it is showing, step into it.
function M.answer()
  if popup.answer_shown() then return popup.focus_answer() end
  if #asked == 0 then return notify("nothing asked yet") end
  show(asked[#asked])
end

--- Pick an earlier question and show its answer again.
function M.history()
  if #asked == 0 then return notify("nothing asked yet") end
  local items = {}
  for i = #asked, 1, -1 do table.insert(items, asked[i]) end
  vim.ui.select(items, { prompt = "froe: asked in this session", format_item = function(e) return e.title end },
    function(e) if e then vim.schedule(function() show(e) end) end end)
end

--- Go on from the project's last session, in an earlier Neovim or the terminal.
function M.resume()
  if busy then return notify("already running", vim.log.levels.WARN) end
  if client then client:stop() end
  client, resume = nil, true
  notify("the next request goes on from the last session")
end

--- Bring the model runtime up via config.launch, e.g. `froe-llamacpp
--- --background ...` for llama.cpp. Independent of the froe process/RPC handshake -
--- this just gets the backend ready before :Froe tries to talk to it.
function M.launch()
  if #M.config.launch == 0 then
    return notify("no launch command configured - set opts.launch in setup()", vim.log.levels.WARN)
  end

  ui.line("")
  ui.line("❯ " .. table.concat(M.config.launch, " "))
  ui.spinner_start()

  local lines = {}
  vim.fn.jobstart(M.config.launch, {
    stdout_buffered = true,
    stderr_buffered = true,
    on_stdout = function(_, data) vim.list_extend(lines, data or {}) end,
    on_stderr = function(_, data) vim.list_extend(lines, data or {}) end,
    on_exit = function(_, code)
      ui.spinner_stop()
      -- A progress bar updates one line in place with "\r", never "\n", so
      -- the whole thing can arrive as a single jobstart "line" - only the
      -- text after the last \r is the actual final state worth keeping.
      for _, raw in ipairs(lines) do
        local tail = raw:match("([^\r]*)$")
        if tail and tail:match("%S") then
          ui.line("  " .. tail)
        end
      end
      if code == 0 then
        notify("launch complete")
      else
        notify("launch failed (exit " .. code .. ")", vim.log.levels.ERROR)
      end
    end,
  })
end

function M.stop()
  if not (client and client:running()) then return end
  client:request("cancel", {}, function() end)
  notify("cancelling")
end

function M.restart()
  if client then client:stop() end
  client = nil
  busy = false
  notify("restarted")
end

--- Run the task on the system clipboard, lines joined. Pasting into the
--- command line keeps only the first line of a multi-line paste: measured
--- 2026-09-28, a prompt copied from a wrapped terminal reached froe cut off at
--- "(2)", and the model was blamed for skipping items it never received.
function M.run_clipboard()
  local text = vim.fn.getreg("+")
  local task = vim.trim((text:gsub("%s+", " ")))
  if task == "" then return notify("clipboard is empty") end
  M.run(task)
end

function M.setup(opts)
  M.config = vim.tbl_deep_extend("force", M.config, opts or {})

  vim.api.nvim_create_user_command("Froe", function(a)
    if a.args == "" then return notify("usage: :Froe <task>") end
    M.run(a.args)
  end, { nargs = "*", desc = "Run a froe task" })

  vim.api.nvim_create_user_command("FroeVisual", function(a)
    local sel = visual_selection()
    if not sel then return notify("no visual selection") end
    local task = a.args ~= "" and a.args or vim.fn.input("froe: ")
    if task == "" then return end
    M.run(task, sel)
  end, { nargs = "*", range = true, desc = "Run a froe task on the selection" })

  vim.api.nvim_create_user_command("FroeAsk", function(a)
    M.ask(a.range > 0 and visual_selection() or nil)
  end, { range = true, desc = "Ask froe about this place, or the selection" })
  vim.api.nvim_create_user_command("FroeImprove", function()
    local sel = visual_selection()
    if not sel then return notify("select the sketch first") end
    M.improve(sel)
  end, { range = true, desc = "Turn the selected sketch into working code" })
  vim.api.nvim_create_user_command("FroeDo", M.instruction, { desc = 'Carry out the "froe:" comment at the cursor' })
  vim.api.nvim_create_user_command("FroeAnswer", M.answer, { desc = "Show the last answer again, or step into it" })
  vim.api.nvim_create_user_command("FroeHistory", M.history, { desc = "Show an earlier answer of this session" })
  vim.api.nvim_create_user_command("FroeResume", M.resume, { desc = "Go on from the project's last session" })

  vim.api.nvim_create_user_command("FroePaste", M.run_clipboard,
    { desc = "Run the task on the clipboard (safe for long or wrapped prompts)" })

  vim.api.nvim_create_user_command("FroeModel", function(a)
    if a.args == "" then
      notify("model: " .. (M.config.model ~= "" and M.config.model or "auto"))
      return
    end
    M.config.model = a.args == "auto" and "" or a.args
    M.restart()
    notify("model set to " .. a.args)
  end, { nargs = "?", desc = "Show or change the model (restarts the backend)" })

  vim.api.nvim_create_user_command("FroeLaunch", M.launch, { desc = "Bring the model runtime up (config.launch)" })
  vim.api.nvim_create_user_command("FroeStop", M.stop, { desc = "Cancel the running task" })
  vim.api.nvim_create_user_command("FroeRestart", M.restart, { desc = "Restart the froe process" })
  vim.api.nvim_create_user_command("FroeOpen", ui.open, { desc = "Open the log of the session" })
  vim.api.nvim_create_user_command("FroeClose", ui.close, { desc = "Close the froe output" })
  vim.api.nvim_create_user_command("FroeClear", ui.clear, { desc = "Clear the froe output" })

  if M.config.keys then
    vim.keymap.set("n", "<leader>dd", function() M.ask() end, { desc = "froe: ask about here" })
    vim.keymap.set("v", "<leader>dd", ":FroeAsk<cr>", { desc = "froe: ask about the selection", silent = true })
    vim.keymap.set("v", "<leader>di", ":FroeImprove<cr>", { desc = "froe: improve the sketch", silent = true })
    vim.keymap.set("n", "<leader>dx", M.instruction, { desc = "froe: do the froe: comment" })
    vim.keymap.set("n", "<leader>da", M.answer, { desc = "froe: answer again" })
    vim.keymap.set("n", "<leader>dh", M.history, { desc = "froe: earlier answers" })
    vim.keymap.set("n", "<leader>dc", M.run_clipboard, { desc = "froe: task from clipboard" })
    vim.keymap.set("n", "<leader>dl", M.launch, { desc = "froe: launch model runtime" })
    vim.keymap.set("n", "<leader>ds", M.stop, { desc = "froe: stop" })
    vim.keymap.set("n", "<leader>do", ui.toggle, { desc = "froe: session log" })
  end
end

return M
