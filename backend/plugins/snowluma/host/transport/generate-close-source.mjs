import {WebSocketServer} from 'ws'
import {once} from 'node:events'
import {readFileSync,writeFileSync} from 'node:fs'
const sockets=new Set()
let closeFrame,physicalClose
const frameSeen=new Promise(r=>closeFrame=r),closed=new Promise(r=>physicalClose=r)
const server=new WebSocketServer({host:'127.0.0.1',port:0})
await once(server,'listening')
server.on('connection',socket=>{
 sockets.add(socket)
 socket.on('close',()=>{sockets.delete(socket);physicalClose();if(process.argv.includes('--peer'))console.log(JSON.stringify({event:'physical-close'}))})
 // Decode a real masked close frame, but deliberately never echo it.
 socket._receiver.removeAllListeners('conclude')
 socket._receiver.on('conclude',(code,reason)=>{const frame={code,reason:reason.toString()};closeFrame(frame);if(process.argv.includes('--peer'))console.log(JSON.stringify({event:'close-frame',...frame}))})
 socket.on('message',raw=>{const f=JSON.parse(raw.toString());if(f.action==='get_login_info')socket.send(JSON.stringify({echo:f.echo,status:'ok',retcode:0,data:{user_id:42}}));else if(f.action==='invalid-utf8')socket.send(Buffer.from([255]),{binary:false})})
})
const url=`ws://127.0.0.1:${server.address().port}`
if(process.argv.includes('--peer')){
 console.log(JSON.stringify({url}));process.stdin.resume();process.stdin.on('end',()=>{for(const s of sockets)s.terminate();server.close()})
}
