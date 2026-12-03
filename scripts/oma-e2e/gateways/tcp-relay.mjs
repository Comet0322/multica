// Plain TCP relay: node tcp-relay.mjs <listen-host> <listen-port> <target-host> <target-port>.
// Lets the in-cluster git gateway reach the local GitLab, which listens on
// 127.0.0.1 only.
import net from "node:net";

const [lh, lp, th, tp] = process.argv.slice(2);
if (!tp) throw new Error("usage: tcp-relay.mjs <listen-host> <listen-port> <target-host> <target-port>");
net.createServer(c => {
  const u = net.connect(Number(tp), th);
  c.pipe(u).pipe(c);
  const end = () => { c.destroy(); u.destroy(); };
  c.on("error", end); u.on("error", end);
}).listen(Number(lp), lh, () => console.log(`relay ${lh}:${lp} -> ${th}:${tp}`));
