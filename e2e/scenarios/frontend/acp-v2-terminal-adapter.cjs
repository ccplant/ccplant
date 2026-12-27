const lines = require('node:readline').createInterface({ input: process.stdin })
const sessionId = 'terminal-fixture'
const terminalId = 'terminal'
const toolCallId = 'run'
const send = message => console.log(JSON.stringify({ jsonrpc: '2.0', ...message }))
const update = (sessionUpdate, fields, owner = sessionId) => send({
  method: 'session/update', params: { sessionId: owner, update: { sessionUpdate, ...fields } },
})
const encode = text => Buffer.from(text).toString('base64')

lines.on('line', line => {
  const { id, method, params } = JSON.parse(line)
  const reply = result => send({ id, result })
  switch (method) {
    case 'initialize':
      if (params.protocolVersion !== 2) process.exit(2)
      return reply({ protocolVersion: 2, info: { name: 'terminal-fixture', version: '1' }, capabilities: { session: {} } })
    case 'session/new':
    case 'session/resume':
      return reply({ sessionId })
    case 'session/prompt':
      if (params.prompt[0].text === 'create') {
        update('tool_call_update', { toolCallId, title: 'Run display fixture', kind: 'execute',
          content: [{ type: 'terminal', terminalId }], status: 'in_progress' })
        update('terminal_update', { terminalId, command: 'display fixture', cwd: '/workspace',
          output: { data: encode('original') } })
      } else {
        update('terminal_update', { terminalId, size: { cols: 80, rows: 24 },
          output: { data: encode('replacement\x1b]0;') }, exitStatus: { exitCode: 7 } })
        update('terminal_output_chunk', { terminalId, data: encode('hidden control text\x07\nvisible tail') })
        update('terminal_output_chunk', { terminalId, data: encode('foreign output') }, 'foreign-session')
        update('tool_call_update', { toolCallId, status: 'completed' })
      }
      return reply({ messageId: params.prompt[0].text })
    case 'session/close':
      reply({})
      return update('terminal_output_chunk', { terminalId, data: encode('after close') })
    default:
      return send({ id, error: { code: -32601, message: 'unknown method' } })
  }
})
