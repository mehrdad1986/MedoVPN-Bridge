const { test, after } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
let miniflarePath;
try { miniflarePath = require.resolve('miniflare'); }
catch (_) { miniflarePath = require.resolve('miniflare', { paths: [path.join(process.env.APPDATA || '', 'npm/node_modules/wrangler')] }); }
const { Miniflare, convertV4MiniflareOptions } = require(miniflarePath);
// The installed workerd supports dates through 2026-10-13. Production keeps
// today's date; set WORKER_TEST_DATE when testing with a newer local runtime.
const testDate = process.env.WORKER_TEST_DATE || '2026-10-13';
const options = {
  rootPath: __dirname,
  cf: false,
  workers: [
    { name: 'relay', modules: true, script: fs.readFileSync(path.join(__dirname, 'worker.js'), 'utf8') + `
      export class TestRelaySocket extends RelaySocket {
        async expireForTest() { await this.alarm(); return true; }
        async expirePendingPollForTest() {
          const pending=this.poll({ack:0});
          await this.alarm();
          return await pending;
        }
      }`, compatibilityDate: testDate,
      durableObjects: { WS_SESSIONS: { className: 'TestRelaySocket', useSQLite: true } },
      bindings: { ACCESS_KEY: 'test-only-key' }, outboundService: 'origin' },
    { name: 'origin', modules: true, compatibilityDate: testDate, script: `
      export default { async fetch(r) {
        if (new URL(r.url).pathname === '/request-headers') return Response.json(Object.fromEntries(r.headers));
        if (r.headers.get('Upgrade') === 'websocket') {
          const [client,server] = Object.values(new WebSocketPair()); server.accept();
          server.addEventListener('message', event => {
            if (new URL(r.url).pathname === '/empty-burst') {
              for (let i=0;i<1100;i++) server.send('');
              server.close(1000, 'Empty burst complete');
            } else if (new URL(r.url).pathname === '/burst') {
              for (let i=0;i<40;i++) server.send('message-'+i);
              server.close(1000, 'Burst complete');
            } else server.send(event.data);
          });
          return new Response(null, {status:101, webSocket:client});
        }
        const headers = new Headers({'content-type':'text/plain'});
        if (new URL(r.url).pathname === '/hop-headers') {
          headers.set('Connection','X-Origin-Hop'); headers.set('X-Origin-Hop','remove me');
          headers.set('X-End-To-End','keep me');
        }
        headers.append('set-cookie','a=1; Path=/'); headers.append('set-cookie','b=2; Path=/');
        return new Response('origin:' + r.method + ':' + new URL(r.url).pathname, {headers});
      }};` }
  ]
};
const mf = new Miniflare(convertV4MiniflareOptions ? convertV4MiniflareOptions(options) : options);
after(async () => { await mf.dispose(); });
async function call(payload, key='test-only-key') {
  const response = await mf.dispatchFetch('https://relay.example/', { method:'POST', headers:{'content-type':'application/json','x-access-key':key}, body:JSON.stringify(payload) });
  return { status:response.status, data:await response.json() };
}
function decoded(reply) { return JSON.parse(Buffer.from(reply.data.b, 'base64').toString()); }
test('Worker authenticates and blocks self-fetch', async () => {
  assert.equal((await call({u:'https://example.com/'},'wrong')).status,401);
  assert.equal((await call({u:'https://relay.example/'})).status,400);
});
test('Worker returns separate cookies and handles long destination URLs', async () => {
  const result = await call({u:'https://example.com/'+'x'.repeat(6000),m:'GET',r:false});
  assert.equal(result.status,200); assert.equal(result.data.s,200);
  assert.equal(result.data.h['set-cookie'].length,2);
  assert.ok(Buffer.from(result.data.b,'base64').toString().startsWith('origin:GET:'));
});
test('Worker capabilities reflect the actual Durable Object binding', async () => {
  const result=decoded(await call({u:'https://medofront.internal/health',m:'GET'}));
  assert.equal(result.service,'medofront-worker'); assert.equal(result.websocket,true); assert.equal(result.host,'relay.example');
});
test('Durable Object carries bidirectional WebSocket data across HTTP calls', async () => {
  const open=decoded(await call({u:'https://example.com/socket',a:'ws-open'}));
  assert.match(open.sid,/^[a-f0-9-]{36}$/); assert.equal(open.closed,false);
  const text=Buffer.from('WhatsApp-style live message').toString('base64');
  const sent=decoded(await call({u:'https://example.com/socket',a:'ws-send',sid:open.sid,seq:1,type:'text',data:text}));
  assert.equal(sent.sent,1);
  const reply=decoded(await call({u:'https://example.com/socket',a:'ws-poll',sid:open.sid,ack:0}));
  assert.equal(reply.events.length,1); assert.equal(reply.events[0].type,'text'); assert.equal(reply.events[0].data,text);
  const duplicate=decoded(await call({u:'https://example.com/socket',a:'ws-send',sid:open.sid,seq:1,type:'text',data:text}));
  assert.equal(duplicate.sent,1);
  const repeat=decoded(await call({u:'https://example.com/socket',a:'ws-poll',sid:open.sid,ack:0}));
  assert.equal(repeat.events[0].seq,reply.events[0].seq);
  const close=decoded(await call({u:'https://example.com/socket',a:'ws-close',sid:open.sid,ack:reply.events[0].seq}));
  assert.equal(close.closed,true);
});
test('Socket close waits until every queued message has been delivered', async () => {
  const target='https://example.com/burst';
  const open=decoded(await call({u:target,a:'ws-open'}));
  await call({u:target,a:'ws-send',sid:open.sid,seq:1,type:'text',data:Buffer.from('start').toString('base64')});
  const messages=[];let ack=0,closed=false;
  for(let i=0;i<10&&!closed;i++) {
    const poll=decoded(await call({u:target,a:'ws-poll',sid:open.sid,ack}));
    for(const event of poll.events) { messages.push(Buffer.from(event.data,'base64').toString());ack=event.seq; }
    closed=poll.closed;
  }
  assert.equal(closed,true);
  assert.deepEqual(messages,Array.from({length:40},(_,i)=>'message-'+i));
  await call({u:target,a:'ws-close',sid:open.sid,ack});
});
test('Empty WebSocket messages cannot create an unbounded queue', async () => {
  const target='https://example.com/empty-burst';
  const open=decoded(await call({u:target,a:'ws-open'}));
  await call({u:target,a:'ws-send',sid:open.sid,seq:1,type:'text',data:Buffer.from('start').toString('base64')});
  let count=0,ack=0,closed=false;
  for(let i=0;i<40&&!closed;i++) {
    const poll=decoded(await call({u:target,a:'ws-poll',sid:open.sid,ack}));
    for(const event of poll.events) { count++;ack=event.seq; }
    closed=poll.closed;
  }
  assert.equal(closed,true);
  assert.ok(count>0&&count<=1024,'queue retained '+count+' zero-byte messages');
  await call({u:target,a:'ws-close',sid:open.sid,ack});
});

test('Worker drops request headers nominated by Connection', async () => {
  const result=decoded(await call({u:'https://example.com/request-headers',h:{
    Connection:'X-Origin-Hop','X-Origin-Hop':'remove me','X-End-To-End':'keep me'
  }}));
  assert.equal(result['x-origin-hop'],undefined);
  assert.equal(result['x-end-to-end'],'keep me');
});

test('Worker drops response headers nominated by Connection', async () => {
  const result=await call({u:'https://example.com/hop-headers'});
  assert.equal(result.data.h['x-origin-hop'],undefined);
  assert.equal(result.data.h['x-end-to-end'],'keep me');
});

test('expired WebSocket sessions keep returning a closed reply', async () => {
  const target='https://example.com/expiry';
  const open=decoded(await call({u:target,a:'ws-open'}));
  const namespace=await mf.getDurableObjectNamespace('WS_SESSIONS','relay');
  await namespace.getByName(open.sid).expireForTest();
  for(let i=0;i<2;i++) {
    const result=await call({u:target,a:'ws-poll',sid:open.sid,ack:0});
    assert.equal(result.status,200);
    assert.equal(decoded(result).closed,true);
    assert.deepEqual(decoded(result).events,[]);
  }
});

test('expiry wakes an outstanding WebSocket poll without accessing deleted tables', async () => {
  const open=decoded(await call({u:'https://example.com/pending-expiry',a:'ws-open'}));
  const namespace=await mf.getDurableObjectNamespace('WS_SESSIONS','relay');
  const reply=await namespace.getByName(open.sid).expirePendingPollForTest();
  assert.equal(reply.closed,true);
  assert.deepEqual(reply.events,[]);
});
