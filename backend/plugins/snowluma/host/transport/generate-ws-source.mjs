import {WebSocketServer} from 'ws'
import {readFileSync,writeFileSync} from 'node:fs'
import {once} from 'node:events'
import {createHash} from 'node:crypto'
const requests=[],connections=[],closes=[],sockets=new Set()
const server=new WebSocketServer({host:'127.0.0.1',port:0,perMessageDeflate:process.argv.includes("--window9")?{clientMaxWindowBits:9}:true})
await once(server,'listening')
server.on('connection',(socket,request)=>{
 sockets.add(socket);let lastAction;socket.on('close',(code,reason)=>{closes.push({action:lastAction,code,reason:reason.toString()});sockets.delete(socket)})
 connections.push({authorization:request.headers.authorization,origin:request.headers.origin??null,compression:socket.extensions.includes('permessage-deflate')})
 socket.on('message',raw=>{
  const frame=JSON.parse(raw.toString());lastAction=frame.action;requests.push({action:frame.action,params:frame.action==='large-request'?{length:frame.params.text.length,sha256:createHash('sha256').update(frame.params.text).digest('hex')}:frame.params,echo:typeof frame.echo==='string'&&/^[0-9a-f-]{36}$/.test(frame.echo)})
  const send=(status,retcode,data)=>socket.send(JSON.stringify({echo:frame.echo,status,retcode,data}))
  switch(frame.action){
   case 'get_login_info':send('ok',0,{user_id:42});break
   case 'ok':send('ok',0,{answer:1});break
   case 'large-request':send('ok',0,{length:frame.params.text.length,sha256:createHash('sha256').update(frame.params.text).digest('hex'),compressed:socket._receiver._compressed});break
   case 'compressed':send('ok',0,{text:'repeated-context-'.repeat(1024)});break
   case 'failed':send('failed',1,{});break
   case 'unsupported':send('failed',1404,{});break
   case 'invalid':send('failed',1400,{});break
   case 'string-code':send('ok','0',{});break
   case 'hold':break
   case 'disconnect':socket.close();break
   case 'invalid-utf8':socket.send(Buffer.from([255]),{binary:false});break
   case 'over-limit':socket.send('x'.repeat(8*1024*1024+1));break
   case 'binary-event':socket.send(Buffer.concat([Buffer.from('{"self_id":42,"post_type":"message","message_type":"group","group_id":99,"user_id":7,"message_id":10,"time":1700000000,"message":[{"type":"text","data":{"text":"'),Buffer.from([255]),Buffer.from('"}}]}')]),{binary:true});send('ok',0,{});break
   case 'inspect':send('ok',0,{requests,connections,closes});break
   default:send('failed',1404,{})
  }
 })
})
const url=`ws://127.0.0.1:${server.address().port}`
if(process.argv.includes('--peer')){
 console.log(JSON.stringify({url}))
 process.stdin.resume();process.stdin.on('end',()=>{for(const socket of sockets)socket.terminate();server.close()})
}
