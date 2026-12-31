-- nvim --headless -u NONE -l nvim/tests/run.lua
local here = vim.fn.fnamemodify(debug.getinfo(1, "S").source:sub(2), ":p:h")
vim.opt.runtimepath:prepend(vim.fn.fnamemodify(here, ":h"))
local dir = vim.fn.tempname()
vim.fn.mkdir(dir, "p")
vim.cmd.cd(dir)
vim.env.FAKE_LOG = dir .. "/log"
vim.o.columns, vim.o.lines, vim.o.autoread = 120, 40, true

local failed, checks = 0, 0
local function check(ok, what)
  checks = checks + 1
  if not ok then failed = failed + 1; io.stderr:write("FAIL " .. what .. "\n") end
end
local function eq(got, want, what)
  check(vim.deep_equal(got, want), what .. "\n  got  " .. vim.inspect(got) .. "\n  want " .. vim.inspect(want))
end
local function wait(cond, what) check(vim.wait(5000, cond, 20), "timed out: " .. what) end
local function settle() vim.wait(120) end
local function lines() return vim.api.nvim_buf_get_lines(0, 0, -1, false) end
local function open(name, text) vim.fn.writefile(text, name); vim.cmd("edit! " .. name) end
local function requests() return vim.tbl_map(vim.json.decode, vim.fn.readfile(vim.env.FAKE_LOG)) end
local function floats()
  return #vim.tbl_filter(function(w) return vim.api.nvim_win_get_config(w).relative ~= "" end, vim.api.nvim_list_wins())
end

-- Finding instructions in different languages.
local instruct = require("froe.instruct")
for _, c in ipairs({
  { { "// froe: add a main" }, "add a main" },
  { { "  #froe: add a main" }, "add a main" },
  { { "# Froe: add a main,", "# with arguments", "x = 1" }, "add a main,\nwith arguments" },
  { { "-- froe: index this" }, "index this" },
  { { "/* froe: shorter */" }, "shorter" },
  { { "<!-- froe: a table here -->" }, "a table here" },
  { { "/// froe: doc", "// another comment" }, "doc" },
}) do eq((instruct.find(c[1])[1] or {}).text, c[2], "instruction in " .. c[1][1]) end
eq(#instruct.find({ "// a froe: in the middle", 'print("froe: x")', "// just a comment" }), 0, "ordinary lines are no instructions")
eq(#instruct.find({ "// froe: one", "// froe: two" }), 2, "two instructions in a row")
eq(instruct.at({ "// froe: one", "", "// froe: two" }, 3).text, "two", "the one at the cursor")
eq(instruct.at({ "x", "// froe: one" }, 1).text, "one", "the only one, from anywhere")
check(instruct.at({ "// froe: one", "", "// froe: two" }, 2) == nil, "between two it does not guess")

local froe, popup, ui = require("froe"), require("froe.popup"), require("froe.ui")
froe.setup({ cmd = here .. "/fake-froe", keys = false })
local key = "y"
vim.fn.getcharstr = function() return key end

-- A question sends the place, unsaved text included, and pops the answer up.
open("a.py", { "def f():", "    pass" })
vim.api.nvim_buf_set_lines(0, 2, 2, false, { "x = f()" })
vim.api.nvim_win_set_cursor(0, { 3, 0 })
froe.run("what is this?")
wait(popup.answer_shown, "the answer")
local r = requests()[1]
eq({ r.file, r.cursor, r.around }, { "a.py", 3, "def f():\n    pass\nx = f()" }, "the place sent with a question")
eq(#vim.api.nvim_tabpage_list_wins(0), 2, "no split: the code and the pop-up")
settle(); vim.api.nvim_win_set_cursor(0, { 1, 0 }); vim.cmd("doautocmd CursorMoved")
check(not popup.answer_shown(), "the answer closes when the cursor moves on")
for _ = 1, 2 do froe.answer(); check(popup.answer_shown(), "the answer comes back"); popup.close_answer() end
froe.answer(); froe.answer()
eq(vim.bo.filetype, "markdown", "asking twice steps into the answer")
vim.api.nvim_feedkeys("q", "xt", false)
eq(floats(), 0, "q closes the answer")

-- An instruction: saved, carried out, taken out, remembered.
open("b.py", { "a = 1", "# froe: write b.py", "# please", "b = 2" })
vim.api.nvim_win_set_cursor(0, { 3, 0 })
froe.instruction()
wait(popup.answer_shown, "the instruction's answer")
eq(lines(), { "a = 1", "b = 2", "added by froe" }, "the comment is gone and the change is there")
eq(vim.fn.readfile("b.py"), lines(), "and on disk")
popup.close_answer()

-- Declined: nothing was done, so the instruction stays.
open("c.py", { "# froe: write c.py" })
key = "n"
froe.instruction()
wait(popup.answer_shown, "the declined instruction's answer")
eq(lines(), { "# froe: write c.py" }, "a declined instruction stays")
popup.close_answer()

-- Declined with a reason. The first try is left empty, which asks again.
open("w.py", { "# froe: write w.py" })
key = "w"
local typed, input = { "", " use b.py " }, vim.fn.input
vim.fn.input = function() return table.remove(typed, 1) end
froe.instruction()
wait(popup.answer_shown, "the answer after a reason")
vim.fn.input = input
eq(#typed, 0, "an empty reason goes back to the question")
eq(lines(), { "# froe: write w.py" }, "declined with a reason, nothing changed")
popup.close_answer()

-- Typed in while froe worked: neither version is thrown away.
open("e.py", { "# froe: write e.py" })
key = "y"
local real = popup.approve
popup.approve = function(...)
  vim.api.nvim_buf_set_lines(0, 1, 1, false, { "typed meanwhile" })
  return real(...)
end
froe.instruction()
wait(popup.answer_shown, "the answer after typing")
popup.approve = real
eq(lines(), { "# froe: write e.py", "typed meanwhile" }, "what the user typed is still there")
eq(vim.fn.readfile("e.py"), { "# froe: write e.py", "added by froe" }, "and froe's version is still on disk")
popup.close_answer()

-- A failure says so and leaves everything usable.
open("d.py", { "# froe: fail" })
froe.instruction()
wait(popup.answer_shown, "the failure")
eq(lines(), { "# froe: fail" }, "a failed instruction stays")
popup.close_answer()

-- Moved to another file meanwhile: a note, not a pop-up over other code.
froe.run("slow question")
vim.cmd("edit! a.py")
wait(function() return floats() == 1 and not popup.answer_shown() end, "the note that it is done")
popup.note(nil)

-- The log is a pop-up that toggles.
ui.toggle(); eq(floats(), 1, "the log opens")
check(table.concat(lines(), "\n"):find("write b.py", 1, true), "the log has the instruction")
check(table.concat(lines(), "\n"):find("report: ~/reports/one.md", 1, true), "the log names the report of a failed run")
check(table.concat(lines(), "\n"):find("declined: use b.py", 1, true), "the log has the reason for a no")
ui.toggle(); eq(floats(), 0, "the log closes")

io.stdout:write(("%d checks, %d failed\n"):format(checks, failed))
os.exit(failed == 0 and 0 or 1)
