-- Instructions written in the code: comments that start with "froe:".
--
--   // froe: add a way to run this,
--   // with the numbers from the command line
--
-- Reads and removes them. Running them is init.lua's job.

local M = {}

local LEADERS = { "///", "//", "#", "--", ";;", ";", "%%", "%", '"' }

--- The comment leader a line starts with and the text after it.
local function comment(line)
  local body = line:match("^%s*(.*)$")
  for _, l in ipairs(LEADERS) do
    if body:sub(1, #l) == l then return l, (body:sub(#l + 1):gsub("^%s", "")) end
  end
  -- One-line block comments: /* froe: ... */ and <!-- froe: ... -->
  local inner = body:match("^/%*%s*(.-)%s*%*/%s*$")
  if inner then return "/*", inner end
  inner = body:match("^<!%-%-%s*(.-)%s*%-%->%s*$")
  if inner then return "<!--", inner end
end

local function starts(line)
  local leader, text = comment(line)
  if not leader then return end
  local rest = text:match("^[Ff][Rr][Oo][Ee]:%s*(.*)$")
  if rest then return leader, rest end
end

--- Every instruction in the lines: { first, last, text, lines }, 1-based. It goes
--- on over the comment lines right below, with the same leader.
function M.find(lines)
  local found, i = {}, 1
  while i <= #lines do
    local leader, text = starts(lines[i])
    if leader then
      local item = { first = i, last = i, text = { text }, lines = { lines[i] } }
      while leader ~= "/*" and leader ~= "<!--" and lines[item.last + 1] and not starts(lines[item.last + 1]) do
        local l, more = comment(lines[item.last + 1])
        if l ~= leader then break end
        item.last = item.last + 1
        table.insert(item.text, more)
        table.insert(item.lines, lines[item.last])
      end
      item.text = vim.trim(table.concat(item.text, "\n"))
      table.insert(found, item)
      i = item.last
    end
    i = i + 1
  end
  return found
end

--- The instruction meant from a cursor line: the one the cursor is on, or the
--- only one there is. Otherwise nil and why.
function M.at(lines, cursor)
  local all = M.find(lines)
  for _, it in ipairs(all) do
    if cursor >= it.first and cursor <= it.last then
      if it.text == "" then return nil, "the comment says nothing after froe:" end
      return it
    end
  end
  if #all == 1 and all[1].text ~= "" then return all[1] end
  if #all == 0 then return nil, 'no "froe:" comment in this file' end
  return nil, "there are " .. #all .. " froe: comments - put the cursor on one"
end

--- Remove an instruction from a buffer, wherever it has moved to. False when it
--- is no longer there, because froe or the user took it out already.
function M.remove(buf, item)
  local lines = vim.api.nvim_buf_get_lines(buf, 0, -1, false)
  local best
  for i = 1, #lines - #item.lines + 1 do
    local same = true
    for j, l in ipairs(item.lines) do
      if lines[i + j - 1] ~= l then same = false; break end
    end
    if same and (not best or math.abs(i - item.first) < math.abs(best - item.first)) then best = i end
  end
  if not best then return false end
  vim.api.nvim_buf_set_lines(buf, best - 1, best - 1 + #item.lines, false, {})
  return true
end

return M
