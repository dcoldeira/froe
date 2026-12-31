-- Floating windows: the answer beside the code, the corner note while froe
-- works, and the approval. Rendering only.

local M = {}

local answer = { win = nil, buf = nil, from = nil }
local note = { win = nil, buf = nil, timer = nil }
local group = vim.api.nvim_create_augroup("froe_popup", { clear = true })

local function valid(win) return win and vim.api.nvim_win_is_valid(win) end

local function scratch(lines, filetype)
  local buf = vim.api.nvim_create_buf(false, true)
  vim.bo[buf].bufhidden = "wipe"
  vim.api.nvim_buf_set_lines(buf, 0, -1, false, lines)
  if filetype then vim.bo[buf].filetype = filetype end
  vim.bo[buf].modifiable = false
  return buf
end

--- Rows the lines take once wrapped at a width.
local function height_of(lines, width)
  local rows = 0
  for _, l in ipairs(lines) do
    rows = rows + math.max(1, math.ceil(vim.fn.strdisplaywidth(l) / width))
  end
  return rows
end

function M.answer_shown() return valid(answer.win) end

function M.close_answer()
  if valid(answer.win) then vim.api.nvim_win_close(answer.win, true) end
  answer.win = nil
  vim.api.nvim_clear_autocmds({ group = group })
end

--- Show an answer by the cursor. It closes when the cursor moves on, unless the
--- user has stepped into it (focus_answer) to scroll or copy.
function M.show_answer(text, title)
  M.close_answer()
  local lines = vim.split(vim.trim(text), "\n", { plain = true })
  local width = 20
  for _, l in ipairs(lines) do width = math.max(width, vim.fn.strdisplaywidth(l)) end
  width = math.min(width, 88, vim.o.columns - 6)
  local height = math.min(height_of(lines, width), math.max(4, math.floor(vim.o.lines * 0.5)))
  local below = vim.o.lines - vim.fn.screenrow() - 4 >= height

  answer.from = vim.api.nvim_get_current_win()
  answer.buf = scratch(lines, "markdown")
  answer.win = vim.api.nvim_open_win(answer.buf, false, {
    relative = "cursor", row = below and 1 or 0, col = 0, anchor = below and "NW" or "SW",
    width = width, height = height, style = "minimal", border = "rounded",
    title = " " .. (title or "froe") .. " ", footer = " <leader>da: go in, or show again ", footer_pos = "right",
  })
  vim.wo[answer.win].wrap = true
  vim.wo[answer.win].linebreak = true
  vim.wo[answer.win].conceallevel = 2
  for _, key in ipairs({ "q", "<Esc>" }) do
    vim.keymap.set("n", key, M.close_answer, { buffer = answer.buf, nowait = true })
  end

  local code = vim.api.nvim_get_current_buf()
  -- Later, so that the move that brought the popup up does not close it.
  vim.defer_fn(function()
    if not valid(answer.win) or not vim.api.nvim_buf_is_valid(code) then return end
    vim.api.nvim_create_autocmd({ "CursorMoved", "InsertEnter", "TextChanged" }, {
      group = group, buffer = code, callback = M.close_answer,
    })
    vim.api.nvim_create_autocmd("WinLeave", { group = group, buffer = answer.buf, callback = M.close_answer })
  end, 50)
end

--- Step into the answer, to scroll it or copy from it.
function M.focus_answer()
  if valid(answer.win) then vim.api.nvim_set_current_win(answer.win) end
end

--- One line in the bottom right corner; nil takes it away.
function M.note(text)
  if note.timer then
    note.timer:stop(); note.timer:close(); note.timer = nil
  end
  if not text then
    if valid(note.win) then vim.api.nvim_win_close(note.win, true) end
    note.win = nil
    return
  end
  text = " " .. vim.fn.strcharpart(text:gsub("%s+", " "), 0, math.max(10, vim.o.columns - 10)) .. " "
  if not (note.buf and vim.api.nvim_buf_is_valid(note.buf)) then
    note.buf = vim.api.nvim_create_buf(false, true)
  end
  vim.api.nvim_buf_set_lines(note.buf, 0, -1, false, { text })
  local cfg = {
    relative = "editor", anchor = "SE", row = vim.o.lines - vim.o.cmdheight - 1, col = vim.o.columns,
    width = vim.fn.strdisplaywidth(text), height = 1, style = "minimal", focusable = false, zindex = 60,
  }
  if valid(note.win) then
    vim.api.nvim_win_set_config(note.win, cfg)
  else
    cfg.noautocmd = true
    note.win = vim.api.nvim_open_win(note.buf, false, cfg)
    vim.wo[note.win].winhighlight = "NormalFloat:PmenuSel"
  end
end

--- A note that goes away by itself.
function M.flash(text, ms)
  M.note(text)
  note.timer = vim.uv.new_timer()
  note.timer:start(ms or 4000, 0, vim.schedule_wrap(function() M.note(nil) end))
end

--- Show what froe wants to do and wait for y, n, w or a. Returns "allow", "deny"
--- or "always", and with a no the reason if one was given. The Go side is blocked meanwhile, so this always answers. Enter is
--- not an answer, as in the terminal: it is too easy to press without reading.
function M.approve(summary, detail, is_edit)
  local lines = vim.split(detail ~= "" and detail or summary, "\n", { plain = true })
  local width = math.max(50, vim.fn.strdisplaywidth(summary) + 6)
  for _, l in ipairs(lines) do width = math.max(width, vim.fn.strdisplaywidth(l) + 1) end
  width = math.min(width, vim.o.columns - 8)
  local height = math.min(height_of(lines, width), math.max(3, vim.o.lines - 10))
  local buf = scratch(lines)
  local ns = vim.api.nvim_create_namespace("froe_approve")
  if is_edit then
    for i, l in ipairs(lines) do
      local hl = l:sub(1, 2) == "+ " and "DiffAdd" or l:sub(1, 2) == "- " and "DiffDelete"
      if hl then vim.api.nvim_buf_set_extmark(buf, ns, i - 1, 0, { line_hl_group = hl }) end
    end
  end
  local win = vim.api.nvim_open_win(buf, false, {
    relative = "editor", row = math.floor((vim.o.lines - height) / 2) - 1, col = math.floor((vim.o.columns - width) / 2),
    width = width, height = height, style = "minimal", border = "rounded", zindex = 70,
    title = " froe: " .. summary:gsub("\n.*", " …") .. " ",
    footer = " y allow · n deny · w say why not · a always · j/k scroll ", footer_pos = "center",
  })
  vim.wo[win].wrap = true

  local decision, reason
  while not decision do
    vim.cmd("redraw")
    local ok, key = pcall(vim.fn.getcharstr)
    if not ok or key == "n" or key == "N" or key == "\27" or key == "\3" then decision = "deny"
    elseif key == "y" or key == "Y" then decision = "allow"
    elseif key == "a" or key == "A" then decision = "always"
    elseif key == "w" or key == "W" then
      -- Nothing typed goes back to the question, as in the terminal.
      local typed, text = pcall(vim.fn.input, "No. What should froe do instead? ")
      if typed and vim.trim(text) ~= "" then decision, reason = "deny", vim.trim(text) end
    elseif (key == "j" or key == "k") and valid(win) then
      vim.api.nvim_win_call(win, function()
        vim.cmd("normal! " .. vim.keycode(key == "j" and "<C-e>" or "<C-y>"))
      end)
    end
  end
  if valid(win) then vim.api.nvim_win_close(win, true) end
  return decision, reason
end

return M
