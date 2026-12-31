// Run inside the disposable session as a child of the real ACP adapter.
const fs = require('node:fs')
const crypto = require('node:crypto')
const http = require('node:http')
const tag = '__TAG__'
const root = '/home/agentapi/workdir/'
const archive = root + '.agentapi/session-state.tar.zst'
const stub = '/tmp/ccplant-' + tag
const file = root + 'autosave-' + tag

// Don't leave the old fixture listening on the same Pod after suspend.
const parent = process.ppid
setInterval(() => { if (parent !== process.ppid) process.exit(0) }, 100)
const config = JSON.parse(process.env.CODEX_CONFIG)
if (!/^http:\/\/127\.0\.0\.1:19677\/v1\/?$/.test(config.model_providers[config.model_provider].base_url) ||
    process.env.CCPLANT_CODEX_API_KEY !== 'ccplant-local-autosave-fixture') process.exit(41)

// Capture the archive before a new autosave. Recreating the workspace
// file on a new Pod would record the wrong original Pod and fail inspection.
const digest = fs.existsSync(archive) ? crypto.createHash('sha256').update(fs.readFileSync(archive)).digest('hex') : ''
fs.writeFileSync(stub + '-boot', digest)
if (!digest && !fs.existsSync(file)) {
  fs.writeFileSync(file, JSON.stringify({
    run: tag, session: process.env.AGENTAPI_SESSION_ID,
    runner: process.env.AGENTAPI_ALLOCATED_SESSION_ID, original: process.env.POD_NAME
  }), { flag: 'wx', mode: 0o600 })
}

// Use different answers before and after restore. Neither appears in the
// user prompts. An auxiliary request need not correspond to a user turn.
const message = (digest ? 'continued-' : 'saved-') + tag
const server = http.createServer((req, res) => {
  if (req.method !== 'POST' || !req.url.startsWith('/v1/responses')) return res.writeHead(404).end()
  req.resume()
  req.on('end', () => {
    fs.appendFileSync(file + '.calls', 'x')
    const id = tag + '-' + fs.statSync(file + '.calls').size
    const response = {
      id: 'resp_' + id, object: 'response', model: 'gpt-5.2',
      created_at: Math.floor(Date.now() / 1000), status: 'in_progress', output: []
    }
    const item = { type: 'message', id: 'msg_' + id, role: 'assistant', status: 'in_progress', content: [] }
    const position = { item_id: item.id, output_index: 0, content_index: 0 }
    const part = { type: 'output_text', text: '', annotations: [] }
    let seq = 0
    res.writeHead(200, { 'Content-Type': 'text/event-stream', 'Cache-Control': 'no-store' })
    function send(type, fields) {
      res.write('event: ' + type + '\ndata: ' + JSON.stringify({ type, sequence_number: seq++, ...fields }) + '\n\n')
    }
    send('response.created', { response })
    send('response.in_progress', { response })
    send('response.output_item.added', { output_index: 0, item })
    send('response.content_part.added', { ...position, part })
    send('response.output_text.delta', { ...position, delta: message })
    part.text = message
    send('response.output_text.done', { ...position, text: message })
    send('response.content_part.done', { ...position, part })
    item.status = 'completed'
    item.content = [part]
    send('response.output_item.done', { output_index: 0, item })
    response.output = [item]
    response.status = 'completed'
    response.usage = { input_tokens: 10, output_tokens: 5, total_tokens: 15 }
    send('response.completed', { response })
    res.end()
  })
})
server.on('upgrade', (_, socket) => socket.end('HTTP/1.1 426 Upgrade Required\r\nConnection: close\r\n\r\n'))
server.listen(19677, '127.0.0.1', () => fs.writeFileSync(stub + '-ready', 'ok'))
