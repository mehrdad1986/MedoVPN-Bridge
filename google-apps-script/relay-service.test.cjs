const {test}=require('node:test');
const assert=require('node:assert/strict');
const fs=require('node:fs');
const path=require('node:path');
const vm=require('node:vm');

function setup({workerURL='https://configured.example/', workerKey='', batchFailure=false}={}){
  const calls=[];
  const context=vm.createContext({
    ContentService:{MimeType:{JSON:'application/json'},createTextOutput:text=>({text,setMimeType(){return this;}})},
    UrlFetchApp:{fetchAll:()=>{if(batchFailure)throw new Error('partial network failure');return [];},fetch:(url,options)=>{
      calls.push({url,options});
      return {getResponseCode:()=>200,getContentText:()=>JSON.stringify({s:200,h:{},b:Buffer.from(JSON.stringify({service:'medofront-worker',host:new URL(url).hostname})).toString('base64')})};
    }}});
  const source=fs.readFileSync(path.join(__dirname,'code.gs'),'utf8')
    .replace('const AUTH_KEY = "";','const AUTH_KEY = "test-gas-key";')
    .replace('const WORKER_URL = "";','const WORKER_URL = '+JSON.stringify(workerURL)+';')
    .replace('const WORKER_KEY = "";','const WORKER_KEY = '+JSON.stringify(workerKey)+';');
  vm.runInContext(source,context,{filename:'code.gs'});
  return {calls,post:payload=>JSON.parse(context.doPost({postData:{contents:JSON.stringify(payload)}}).text)};
}

test('independent Worker diagnostic uses its URL/key from Apps Script',()=>{
  const {calls,post}=setup();
  const result=post({k:'test-gas-key',a:'worker-health',workerURL:'https://optional.example/',workerKey:'test-worker-key'});
  assert.equal(result.s,200);assert.equal(calls.length,1);
  assert.equal(calls[0].url,'https://optional.example/');
  assert.equal(calls[0].options.headers['x-access-key'],'test-worker-key');
  assert.equal(calls[0].options.followRedirects,false);
  assert.equal(JSON.parse(calls[0].options.payload).u,'https://medofront.internal/health');
});
test('Worker diagnostics require the Apps Script key',()=>{
  const {calls,post}=setup();assert.match(post({k:'wrong',a:'worker-health'}).e,/unauthorized/);assert.equal(calls.length,0);
});
test('Worker diagnostics reject HTTP and embedded credentials',()=>{
  for(const workerURL of ['http://optional.example/','https://user:password@optional.example/']){
    const {calls,post}=setup();assert.match(post({k:'test-gas-key',a:'worker-health',workerURL}).e,/HTTPS/);assert.equal(calls.length,0);
  }
});

test('normal relay calls do not follow redirects while carrying the Worker key',()=>{
  const {calls,post}=setup({workerKey:'private-worker-key'});
  assert.equal(post({k:'test-gas-key',u:'https://example.com/'}).s,200);
  assert.equal(calls[0].options.headers['x-access-key'],'private-worker-key');
  assert.equal(calls[0].options.followRedirects,false);
});

test('relay configuration rejects HTTP and credential-bearing Worker URLs',()=>{
  for(const workerURL of ['http://configured.example/','https://user:password@configured.example/']){
    const {calls,post}=setup({workerURL,workerKey:'private-worker-key'});
    assert.match(post({k:'test-gas-key',u:'https://example.com/'}).e,/HTTPS|https/);
    assert.equal(calls.length,0);
  }
});

test('batch failures do not repeat WebSocket session creation or POST requests',()=>{
  const {calls,post}=setup({batchFailure:true});
  const result=post({k:'test-gas-key',q:[
    {u:'https://example.com/',m:'GET'},
    {u:'https://example.com/',m:'POST',b:'eA=='},
    {u:'https://example.com/socket',a:'ws-open'}
  ]});
  assert.equal(result.q[0].s,200);
  assert.match(result.q[1].e,/not resent/);
  assert.match(result.q[2].e,/not resent/);
  assert.equal(calls.length,1);
});
