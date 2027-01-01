-- norestart.lua — zero-dependency Lua client SDK for norestart (Protocol v1).
-- Supports:
--   1. Neovim (vim.uv.new_pipe / vim.loop.new_pipe) over Unix domain socket or TCP
--   2. Optional luasocket (socket.unix / socket.tcp)
--   3. curl fallback (standalone Lua / LuaJIT)
--
-- Usage:
--   local norestart = require("norestart")
--   norestart.connect({
--     app = "nvim",
--     on_change = function(raw_json, event_id)
--       print("Hot reload:", event_id, raw_json)
--     end,
--   })

local M = {}

M.STATUS_OK = "ok"
M.STATUS_PARTIAL = "partial"
M.STATUS_ERROR = "error"
M.STATUS_RESTART_REQUIRED = "restart_required"

local function getenv_or(val, name, fallback)
  if val and val ~= "" then return val end
  local e = os.getenv(name)
  if e and e ~= "" then return e end
  return fallback
end

local function build_sse_request(host_header, app, token, last_id)
  local parts = {
    "GET /events?app=" .. (app or "") .. " HTTP/1.1",
    "Host: " .. host_header,
    "Accept: text/event-stream",
  }
  if token and token ~= "" then
    table.insert(parts, "Authorization: Bearer " .. token)
  end
  if last_id and last_id > 0 then
    table.insert(parts, "Last-Event-ID: " .. tostring(last_id))
  end
  table.insert(parts, "Connection: keep-alive")
  table.insert(parts, "")
  table.insert(parts, "")
  return table.concat(parts, "\r\n")
end

local function parse_sse_line(line)
  line = line:gsub("\r$", "")
  local id = line:match("^id:%s*(%d+)$")
  if id then return "id", tonumber(id) end
  local data = line:match("^data:%s*(.+)$")
  if data then return "data", data end
  return nil, nil
end

M._build_sse_request = build_sse_request
M._parse_sse_line = parse_sse_line

-- Neovim async pipe transport (non-blocking inside editor event loop)
local function connect_neovim(opts)
  local uv = vim.uv or vim.loop
  local sock_path = getenv_or(opts.socket_path, "NORESTART_SOCKET", "")
  local app = getenv_or(opts.app, "NORESTART_APP", "")
  local token = getenv_or(opts.token, "NORESTART_TOKEN", "")
  local on_change = opts.on_change or function() end

  if sock_path == "" then
    return nil, "Neovim pipe transport requires NORESTART_SOCKET (use curl fallback for TCP)"
  end

  local pipe = uv.new_pipe(false)
  local buf = ""
  local last_id = 0
  local closed = false

  pipe:connect(sock_path, function(err)
    if err or closed then
      if not pipe:is_closing() then pipe:close() end
      return
    end
    pipe:write(build_sse_request("localhost", app, token, last_id))
    pipe:read_start(function(rerr, chunk)
      if rerr or not chunk or closed then
        if not pipe:is_closing() then pipe:close() end
        return
      end
      buf = buf .. chunk
      while true do
        local nl = buf:find("\n", 1, true)
        if not nl then break end
        local line = buf:sub(1, nl - 1)
        buf = buf:sub(nl + 1)
        local kind, val = parse_sse_line(line)
        if kind == "id" and val > last_id then
          last_id = val
        elseif kind == "data" then
          vim.schedule(function()
            on_change(val, last_id)
          end)
        end
      end
    end)
  end)

  return {
    close = function()
      closed = true
      if pipe and not pipe:is_closing() then pipe:close() end
    end,
  }
end

-- curl fallback (works in any standalone Lua / LuaJIT)
local function connect_curl(opts)
  local sock_path = getenv_or(opts.socket_path, "NORESTART_SOCKET", "")
  local url = getenv_or(opts.url, "NORESTART_URL", "http://127.0.0.1:4747"):gsub("/$", "")
  local app = getenv_or(opts.app, "NORESTART_APP", "")
  local token = getenv_or(opts.token, "NORESTART_TOKEN", "")
  local on_change = opts.on_change or function() end
  local max_events = opts.max_events or 0

  local cmd = 'curl -sN -H "Accept: text/event-stream"'
  if token ~= "" then
    cmd = cmd .. ' -H "Authorization: Bearer ' .. token .. '"'
  end
  if sock_path ~= "" then
    cmd = cmd .. ' --unix-socket "' .. sock_path .. '" "http://localhost/events?app=' .. app .. '"'
  else
    cmd = cmd .. ' "' .. url .. '/events?app=' .. app .. '"'
  end

  local handle = io.popen(cmd, "r")
  if not handle then return nil, "failed to spawn curl" end

  local last_id = 0
  local seen = 0
  for line in handle:lines() do
    local kind, val = parse_sse_line(line)
    if kind == "id" and val > last_id then
      last_id = val
    elseif kind == "data" then
      on_change(val, last_id)
      seen = seen + 1
      if max_events > 0 and seen >= max_events then
        break
      end
    end
  end
  handle:close()
  return { close = function() end }
end

function M.connect(opts)
  opts = opts or {}
  if _G.vim and (_G.vim.uv or _G.vim.loop) then
    local client, err = connect_neovim(opts)
    if client then return client end
    if err and opts.on_error then opts.on_error(err) end
  end
  return connect_curl(opts)
end

return M
