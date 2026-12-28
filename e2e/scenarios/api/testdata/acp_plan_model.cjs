// A Messages API fixture, not an ACP peer. The real Claude adapter must
// translate the checklist tool calls into identified plan operations.
const http = require('node:http');
const names = ['Review checklist', 'Finish checklist'];
const key = 'acp-plan-loopback-fixture';
http.createServer(async (req, res) => {
  if (req.headers['x-api-key'] !== key && req.headers.authorization !== 'Bearer ' + key)
    return res.writeHead(401).end();
  if (req.method !== 'POST' || !req.url.startsWith('/v1/messages'))
    return res.writeHead(404).end();
  let body = '';
  for await (const chunk of req) body += chunk;
  const {messages, model, tools, stream} = JSON.parse(body);
  const calls = messages.flatMap(m => Array.isArray(m.content) ? m.content : [])
    .filter(c => c.type === 'tool_use');
  const blocks = [];
  const call = (name, input) => blocks.push({
    type: 'tool_use', id: 'toolu_plan_' + (calls.length + blocks.length), name, input
  });
  if (!tools?.length) {
    blocks.push({type: 'text', text: 'Planning'});
  } else if (tools.some(t => t.name === 'TodoWrite')) {
    if (calls.length < 2) call('TodoWrite', {todos: names.map(content => ({
      content, activeForm: content, status: calls.length ? 'completed' : 'pending'
    }))});
  } else if (tools.some(t => t.name === 'TaskCreate') && tools.some(t => t.name === 'TaskUpdate')) {
    if (calls.length < 2) {
      const subject = names[calls.length];
      call('TaskCreate', {subject, description: subject});
    } else if (calls.length < 4) {
      call('TaskUpdate', {taskId: String(calls.length - 1), status: 'completed'});
    }
  } else {
    return res.writeHead(400).end();
  }
  if (!blocks.length) blocks.push({type: 'text', text: 'ACP PLAN QA DONE'});
  const stop_reason = blocks[0].type === 'text' ? 'end_turn' : 'tool_use';
  const message = {id: 'msg_plan_' + calls.length, type: 'message', role: 'assistant', model,
    content: [], stop_reason: null, stop_sequence: null, usage: {input_tokens: 10, output_tokens: 1}};
  if (!stream) return res.writeHead(200, {'content-type': 'application/json'})
    .end(JSON.stringify({...message, content: blocks, stop_reason}));
  res.writeHead(200, {'content-type': 'text/event-stream'});
  const send = (type, data) => res.write('event: ' + type + '\ndata: ' + JSON.stringify({type, ...data}) + '\n\n');
  send('message_start', {message});
  blocks.forEach((block, index) => {
    const tool = block.type === 'tool_use';
    send('content_block_start', {index, content_block: tool ? {...block, input: {}} : {type: 'text', text: ''}});
    send('content_block_delta', {index, delta: tool
      ? {type: 'input_json_delta', partial_json: JSON.stringify(block.input)}
      : {type: 'text_delta', text: block.text}});
    send('content_block_stop', {index});
  });
  send('message_delta', {delta: {stop_reason, stop_sequence: null}, usage: {output_tokens: 20}});
  send('message_stop', {});
  res.end();
}).listen(19678, '127.0.0.1');
