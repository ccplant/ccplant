// Invoked via node -e in the test Pod. Never print process environments,
// command lines, workspace content or model requests.
const fs = require('node:fs')
const crypto = require('node:crypto')
const [ns, runner, id, thread, tag, pod, original, action] = process.argv.slice(1)
if (!/^ccplant-pr-[1-9][0-9]*$/.test(ns) || process.env.POD_NAMESPACE !== ns || process.env.POD_NAME !== pod ||
    process.env.AGENTAPI_ALLOCATED_SESSION_ID !== runner || !/^e2e-[a-f0-9]{16}$/.test(tag)) process.exit(31)
const root = '/home/agentapi/workdir/'
const file = root + 'autosave-' + tag
const archive = root + '.agentapi/session-state.tar.zst'
const marker = root + '.agentapi/.session-state-unprompted-codex'
const stub = '/tmp/ccplant-' + tag
if (process.env.AGENTAPI_SESSION_STATE_VOLUME_PATH !== archive) process.exit(32)
const state = JSON.parse(fs.readFileSync(file, 'utf8'))
if (state.run !== tag || state.session !== id || state.runner !== runner) process.exit(33)
if (!state.original || state.original !== original) process.exit(34)
const bootArchive = fs.readFileSync(stub + '-boot', 'utf8')
const acp = [root + '.acp-session-id', root + 'repo/.acp-session-id']
if (!acp.some(p => fs.existsSync(p) && fs.readFileSync(p, 'utf8').trim() === thread)) process.exit(35)

function digest() {
  return fs.existsSync(archive) ? crypto.createHash('sha256').update(fs.readFileSync(archive)).digest('hex') : ''
}

const hash = digest()
const unprompted = fs.existsSync(marker)
if (unprompted && fs.readFileSync(marker, 'utf8').trim() !== thread) process.exit(38)
const calls = fs.existsSync(file + '.calls') ? fs.statSync(file + '.calls').size : 0
const history = '/home/agentapi/.session/acp-history.jsonl'
const prompts = fs.existsSync(history) ? fs.readFileSync(history, 'utf8').split('\n').filter(Boolean)
  .map(line => JSON.parse(line)).filter(e => e.params?.update?.sessionUpdate === 'user_message_chunk').length : 0

function isMainProvisioner(pid) {
  if (!/^[0-9]+$/.test(pid) || Number(pid) < 2) return false
  try {
    const path = '/proc/' + pid + '/'
    const argv = fs.readFileSync(path + 'cmdline', 'utf8').split('\0')
    return argv[1] === 'agent-provisioner' && argv[2] !== 'hc-notification-bridge' &&
      fs.readFileSync(path + 'comm', 'utf8').trim() === 'ccplant' &&
      /^PPid:\s+1$/m.test(fs.readFileSync(path + 'status', 'utf8'))
  } catch { return false }
}

if (action !== 'check') {
  const matches = fs.readdirSync('/proc').filter(isMainProvisioner)
  if (matches.length !== 1 || pod !== original || bootArchive) process.exit(36)
  const pending = stub + '-paused'
  const pid = matches[0]
  if (action === 'resume') {
    if (fs.existsSync(pending) && fs.readFileSync(pending, 'utf8') === pid) {
      process.kill(Number(pid), 'SIGCONT')
      fs.unlinkSync(pending)
    }
  } else {
    const ready = hash ? calls >= 1 && prompts === 1 && !unprompted : calls === 0 && prompts === 0 && unprompted
    if (!ready || action !== 'stop:' + hash) process.exit(37)
    fs.writeFileSync(pending, pid, { flag: 'wx', mode: 0o600 })
    process.kill(Number(pid), 'SIGSTOP')
    if (digest() !== hash) process.exit(39)
  }
}
console.log(JSON.stringify({ archive: hash, bootArchive, unprompted, calls, prompts }))
