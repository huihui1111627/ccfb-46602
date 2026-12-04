package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"sync"
	"time"
)

type Runner struct {
	mu         sync.Mutex
	Sim        *Sim
	Seed       int64
	Mode       string
	Inaccurate bool
	Days       int
	Speed      int // 每 50ms 推进的 tick 数
	Paused     bool
}

func (r *Runner) loop() {
	for {
		time.Sleep(50 * time.Millisecond)
		r.mu.Lock()
		if !r.Paused {
			for i := 0; i < r.Speed; i++ {
				if r.Sim.Now < r.Sim.Horizon {
					r.Sim.Step()
				}
			}
		}
		r.mu.Unlock()
	}
}

func fmtClock(t int) string {
	return fmt.Sprintf("第%d天 %02d:%02d", t/1440+1, (t/60)%24, t%60)
}

func fmtETA(now, eta int) string {
	if eta <= now {
		return "-"
	}
	d := eta - now
	if d >= 1440 {
		return fmt.Sprintf("%d天%d时", d/1440, (d%1440)/60)
	}
	return fmt.Sprintf("%d时%02d分", d/60, d%60)
}

func serveHTTP(r *Runner, port int) {
	http.HandleFunc("/", func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, pageHTML)
	})

	http.HandleFunc("/api/state", func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		defer r.mu.Unlock()
		s := r.Sim
		nodes := []map[string]interface{}{}
		for _, n := range s.Nodes {
			bufBytes := 0
			for _, p := range n.Buffer {
				bufBytes += p.Size
			}
			nodes = append(nodes, map[string]interface{}{
				"id": n.ID, "name": n.Name, "typ": typeName[n.Typ],
				"batt": int(n.Batt), "buf": len(n.Buffer), "bufBytes": bufBytes,
				"gen": n.Generated, "acked": n.Acked, "learned": len(n.Learned),
			})
		}
		rate := 0.0
		if s.m.Generated > 0 {
			rate = float64(s.m.Delivered) / float64(s.m.Generated) * 100
		}
		ackRate := 0.0
		if s.m.AckSent > 0 {
			ackRate = float64(s.m.AckDel) / float64(s.m.AckSent) * 100
		}
		json.NewEncoder(w).Encode(map[string]interface{}{
			"now": s.Now, "clock": fmtClock(s.Now), "horizon": s.Horizon,
			"mode": s.Mode, "inaccurate": s.Inaccurate, "paused": r.Paused, "speed": r.Speed,
			"metrics": map[string]interface{}{
				"generated": s.m.Generated, "delivered": s.m.Delivered,
				"deliveryRate": fmt.Sprintf("%.1f%%", rate),
				"avgLatH":      fmt.Sprintf("%.1f", s.avgLatency()),
				"p95LatH":      fmt.Sprintf("%.1f", s.p95Latency()),
				"expired":      s.m.Expired,
				"copies":       s.m.CopiesMade, "wasted": s.m.WastedCopies,
				"storagePeakKB": s.m.StoragePeak / 1024,
				"ackSent": s.m.AckSent, "ackDel": s.m.AckDel,
				"ackRate": fmt.Sprintf("%.1f%%", ackRate),
				"cmdSent": s.m.CmdSent, "cmdDel": s.m.CmdDel, "repDel": s.m.RepDel,
			},
			"nodes": nodes,
		})
	})

	http.HandleFunc("/api/node", func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		defer r.mu.Unlock()
		s := r.Sim
		id, _ := strconv.Atoi(req.URL.Query().Get("id"))
		if id < 0 || id >= len(s.Nodes) {
			http.Error(w, "bad id", 400)
			return
		}
		n := s.Nodes[id]
		pkts := []map[string]interface{}{}
		for _, p := range n.Buffer {
			path := ""
			for i, h := range p.Path {
				if i > 0 {
					path += "→"
				}
				path += s.Nodes[h.Node].Name
			}
			nh, eta, ok := s.nextHop(n.ID, p.Dst, s.Now)
			nhStr, etaStr := "-", "-"
			if ok {
				nhStr = s.Nodes[nh].Name
				etaStr = fmtETA(s.Now, eta)
			}
			pkts = append(pkts, map[string]interface{}{
				"id": p.ID, "kind": kindName[p.Kind], "dst": s.Nodes[p.Dst].Name,
				"size": p.Size, "prio": p.Prio, "age": (s.Now - p.Created) / 60,
				"tickets": p.Tickets, "path": path, "nextHop": nhStr, "eta": etaStr,
			})
		}
		learned := []map[string]interface{}{}
		for _, lc := range n.Learned {
			learned = append(learned, map[string]interface{}{
				"peer": s.Nodes[lc.Peer].Name, "weekday": lc.Weekday, "hour": lc.Hour,
				"conf": fmt.Sprintf("%.2f", lc.Conf), "hits": lc.Hits, "misses": lc.Misses,
			})
		}
		type pv struct {
			Dst int
			P   float64
		}
		var preds []pv
		for d, p := range n.Pred {
			if p > 0.01 {
				preds = append(preds, pv{d, p})
			}
		}
		sort.Slice(preds, func(i, j int) bool { return preds[i].P > preds[j].P })
		if len(preds) > 12 {
			preds = preds[:12]
		}
		predList := []map[string]interface{}{}
		for _, x := range preds {
			predList = append(predList, map[string]interface{}{
				"dst": s.Nodes[x.Dst].Name, "p": fmt.Sprintf("%.2f", x.P),
			})
		}
		json.NewEncoder(w).Encode(map[string]interface{}{
			"id": n.ID, "name": n.Name, "typ": typeName[n.Typ],
			"batt": int(n.Batt), "cap": n.Cap, "lowThresh": int(LowThresh),
			"battCurve": n.BattCurve, "defCurve": n.DefCurve,
			"gen": n.Generated, "acked": n.Acked, "rateMul": n.RateMul,
			"buffer": pkts, "learned": learned, "pred": predList,
		})
	})

	http.HandleFunc("/api/packets", func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		defer r.mu.Unlock()
		s := r.Sim
		f := req.URL.Query().Get("f")
		ids := s.expiredIDs
		if f == "delivered" {
			ids = s.deliveredIDs
		}
		out := []map[string]interface{}{}
		for i := len(ids) - 1; i >= 0; i-- {
			info := s.pkt[ids[i]]
			if info == nil {
				continue
			}
			path := ""
			for j, h := range info.Path {
				if j > 0 {
					path += "→"
				}
				path += s.Nodes[h.Node].Name
			}
			deliveredT := "-"
			if info.Status == "delivered" {
				deliveredT = fmtClock(info.DeliveredT)
			}
			out = append(out, map[string]interface{}{
				"id": info.ID, "kind": kindName[info.Kind],
				"src": s.Nodes[info.Src].Name, "dst": s.Nodes[info.Dst].Name,
				"created": fmtClock(info.Created), "status": info.Status,
				"deliveredT": deliveredT, "path": path, "copies": info.Copies,
			})
		}
		json.NewEncoder(w).Encode(out)
	})

	http.HandleFunc("/api/control", func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		defer r.mu.Unlock()
		q := req.URL.Query()
		if v := q.Get("speed"); v != "" {
			if x, err := strconv.Atoi(v); err == nil && x > 0 && x <= 5000 {
				r.Speed = x
			}
		}
		if v := q.Get("pause"); v != "" {
			r.Paused = v == "1"
		}
		if q.Get("restart") == "1" {
			mode := q.Get("mode")
			if mode == "" {
				mode = r.Mode
			}
			r.Mode = mode
			r.Inaccurate = q.Get("inaccurate") == "1"
			r.Sim = NewSim(r.Seed, r.Mode, r.Inaccurate, r.Days)
		}
		w.Write([]byte("ok"))
	})

	addr := fmt.Sprintf(":%d", port)
	fmt.Printf("模拟时钟已启动,打开 http://localhost%s 查看 (路由=%s 计划不准=%v)\n", addr, r.Mode, r.Inaccurate)
	http.ListenAndServe(addr, nil)
}

const pageHTML = `<!DOCTYPE html>
<html lang="zh">
<head>
<meta charset="utf-8">
<title>海洋浮标 DTN 模拟</title>
<style>
body{font-family:Menlo,monospace;font-size:13px;margin:12px;background:#0d1117;color:#c9d1d9}
h2{color:#58a6ff;margin:8px 0}
table{border-collapse:collapse;width:100%}
td,th{border:1px solid #30363d;padding:2px 6px;text-align:left;white-space:nowrap}
th{background:#161b22;color:#8b949e}
tr:hover{background:#161b22}
.btn{background:#21262d;border:1px solid #30363d;color:#c9d1d9;padding:3px 10px;cursor:pointer;margin-right:4px}
.btn:hover{border-color:#58a6ff}
.panel{border:1px solid #30363d;border-radius:6px;padding:8px;margin:8px 0}
.cols{display:flex;gap:8px}
.cols>div{flex:1;min-width:0}
.hi{color:#f85149}.ok{color:#3fb950}.warn{color:#d29922}
canvas{background:#161b22;border:1px solid #30363d;width:100%}
a{color:#58a6ff;cursor:pointer}
.small{font-size:11px;color:#8b949e}
</style>
</head>
<body>
<h2>🌊 海洋浮标观测网 · 间歇连通数据转发模拟</h2>
<div class="panel">
  <b id="clock">-</b> &nbsp; 路由: <b id="mode">-</b> &nbsp; 计划不准: <b id="inacc">-</b>
  <span style="float:right">
    <button class="btn" onclick="ctl('pause=1')">暂停</button>
    <button class="btn" onclick="ctl('pause=0')">继续</button>
    速度 <button class="btn" onclick="ctl('speed=5')">慢</button>
    <button class="btn" onclick="ctl('speed=30')">中</button>
    <button class="btn" onclick="ctl('speed=200')">快</button>
    重开:
    <button class="btn" onclick="ctl('restart=1&mode=direct')">仅卫星</button>
    <button class="btn" onclick="ctl('restart=1&mode=plan')">计划路由</button>
    <button class="btn" onclick="ctl('restart=1&mode=prophet')">相遇估计</button>
    <button class="btn" onclick="ctl('restart=1&mode=plan&inaccurate=1')">计划(不准)</button>
    <button class="btn" onclick="ctl('restart=1&mode=prophet&inaccurate=1')">相遇(不准)</button>
  </span>
</div>
<div class="panel" id="metrics"></div>
<div class="cols">
<div>
  <div class="panel" style="max-height:520px;overflow:auto">
    <b>节点</b>
    <select id="tfilter" onchange="renderNodes()">
      <option value="">全部</option><option value="buoy">浮标</option>
      <option value="boat">船</option><option value="satellite">卫星</option><option value="shore">岸站</option>
    </select>
    <table id="nodes"><thead><tr><th>节点</th><th>类型</th><th>电量</th><th>缓存</th><th>送达确认</th><th>学到的偶遇</th></tr></thead><tbody></tbody></table>
  </div>
  <div class="panel" style="max-height:300px;overflow:auto">
    <b>过期被丢弃的包</b> <span class="small">(最近200条)</span>
    <table id="expired"><thead><tr><th>ID</th><th>源</th><th>目的</th><th>产生</th><th>副本</th></tr></thead><tbody></tbody></table>
  </div>
</div>
<div>
  <div class="panel" id="nodeDetail">点击左侧节点查看详情</div>
  <div class="panel" style="max-height:300px;overflow:auto">
    <b>已送达的包</b> <span class="small">(最近200条,含路径)</span>
    <table id="delivered"><thead><tr><th>ID</th><th>类型</th><th>源→目的</th><th>送达时刻</th><th>路径</th></tr></thead><tbody></tbody></table>
  </div>
</div>
</div>
<script>
let S=null, curNode=-1;
async function ctl(q){ await fetch('/api/control?'+q); poll(); }
async function poll(){
  S = await (await fetch('/api/state')).json();
  document.getElementById('clock').textContent = S.clock + (S.paused?' (已暂停)':'') + (S.now>=S.horizon?' (模拟结束)':'');
  document.getElementById('mode').textContent = S.mode;
  document.getElementById('inacc').textContent = S.inaccurate?'是':'否';
  const m=S.metrics;
  document.getElementById('metrics').innerHTML =
    '产生 <b>'+m.generated+'</b> · 送达 <b class="ok">'+m.delivered+'</b> ('+m.deliveryRate+')'+
    ' · 平均延迟 '+m.avgLatH+'h · P95 '+m.p95LatH+'h'+
    ' · 过期丢弃 <b class="hi">'+m.expired+'</b>'+
    ' · 复制 '+m.copies+' (冗余送达 '+m.wasted+')'+
    ' · 存储峰值 '+m.storagePeakKB+'KB'+
    ' · 回执 '+m.ackDel+'/'+m.ackSent+' ('+m.ackRate+')'+
    ' · 指令 '+m.cmdDel+'/'+m.cmdSent+' · 回报 '+m.repDel;
  renderNodes();
  if(curNode>=0) renderNode();
  renderPkts();
}
function renderNodes(){
  const f=document.getElementById('tfilter').value;
  const tb=document.querySelector('#nodes tbody'); tb.innerHTML='';
  for(const n of S.nodes){
    if(f && n.typ!==f) continue;
    const tr=document.createElement('tr');
    const battCls = n.typ==='buoy' ? (n.batt<600?'hi':(n.batt<1200?'warn':'ok')) : '';
    const ack = n.typ==='buoy' ? n.acked+'/'+n.gen : '';
    tr.innerHTML='<td><a onclick="curNode='+n.id+';renderNode()">'+n.name+'</a></td><td>'+n.typ+
      '</td><td class="'+battCls+'">'+(n.typ==='buoy'?n.batt:'')+'</td><td>'+n.buf+'</td><td>'+ack+'</td><td>'+n.learned+'</td>';
    tb.appendChild(tr);
  }
}
async function renderNode(){
  const d = await (await fetch('/api/node?id='+curNode)).json();
  let h='<b>'+d.name+'</b> ('+d.typ+')';
  if(d.typ==='buoy'){
    h+=' · 电量 <b>'+d.batt+'</b>/'+d.cap+' (阈值 '+d.lowThresh+') · 采样倍率 x'+d.rateMul+
       ' · 送达确认 '+d.acked+'/'+d.gen;
    h+='<br><span class="small">电量曲线(绿) / 低电推迟字节(红,按小时)</span><br><canvas id="chart" width="560" height="120"></canvas>';
  }
  if(d.learned.length){
    h+='<br><b>学到的规律偶遇</b><table><tr><th>对方</th><th>星期</th><th>时刻</th><th>置信</th><th>命中</th><th>落空</th></tr>';
    for(const l of d.learned) h+='<tr><td>'+l.peer+'</td><td>'+'日一二三四五六'[l.weekday]+'</td><td>'+l.hour+':00</td><td>'+l.conf+'</td><td>'+l.hits+'</td><td>'+l.misses+'</td></tr>';
    h+='</table>';
  }
  if(d.pred && d.pred.length){
    h+='<b>送达概率估计(Top)</b> ';
    for(const p of d.pred) h+='<span class="small">'+p.dst+':'+p.p+'</span> ';
  }
  h+='<br><b>缓存中的包 ('+d.buffer.length+')</b><table><tr><th>ID</th><th>类型</th><th>目的</th><th>大小</th><th>优先级</th><th>龄期h</th><th>复制额度</th><th>已走路径</th><th>计划下一跳</th><th>预计送达</th></tr>';
  for(const p of d.buffer){
    h+='<tr><td>'+p.id+'</td><td>'+p.kind+'</td><td>'+p.dst+'</td><td>'+p.size+'</td><td>'+p.prio+'</td><td>'+p.age+'</td><td>'+p.tickets+'</td><td class="small">'+p.path+'</td><td>'+p.nextHop+'</td><td>'+p.eta+'</td></tr>';
  }
  h+='</table>';
  document.getElementById('nodeDetail').innerHTML=h;
  if(d.typ==='buoy') drawChart(d);
}
function drawChart(d){
  const c=document.getElementById('chart'); if(!c) return;
  const ctx=c.getContext('2d'), W=c.width, H=c.height;
  const curve=d.battCurve||[], def=d.defCurve||[];
  const n=Math.max(curve.length,1);
  const maxDef=Math.max(...def,1);
  ctx.strokeStyle='#3fb950'; ctx.beginPath();
  curve.forEach((v,i)=>{const x=i/(n-1||1)*W, y=H-4-(v/d.cap)*(H-8); i?ctx.lineTo(x,y):ctx.moveTo(x,y);});
  ctx.stroke();
  ctx.strokeStyle='#f85149'; ctx.beginPath();
  def.forEach((v,i)=>{const x=i/(n-1||1)*W, y=H-4-(v/maxDef)*(H-8)*0.5; i?ctx.lineTo(x,y):ctx.moveTo(x,y);});
  ctx.stroke();
  ctx.strokeStyle='#d29922'; ctx.setLineDash([4,4]); ctx.beginPath();
  const y=H-4-(d.lowThresh/d.cap)*(H-8); ctx.moveTo(0,y); ctx.lineTo(W,y); ctx.stroke(); ctx.setLineDash([]);
}
async function renderPkts(){
  const ex=await (await fetch('/api/packets?f=expired')).json();
  let tb=document.querySelector('#expired tbody'); tb.innerHTML='';
  for(const p of (ex||[]).slice(0,200))
    tb.innerHTML+='<tr><td>'+p.id+'</td><td>'+p.src+'</td><td>'+p.dst+'</td><td>'+p.created+'</td><td>'+p.copies+'</td></tr>';
  const de=await (await fetch('/api/packets?f=delivered')).json();
  tb=document.querySelector('#delivered tbody'); tb.innerHTML='';
  for(const p of (de||[]).slice(0,200))
    tb.innerHTML+='<tr><td>'+p.id+'</td><td>'+p.kind+'</td><td>'+p.src+'→'+p.dst+'</td><td>'+p.deliveredT+'</td><td class="small">'+p.path+'</td></tr>';
}
poll(); setInterval(poll, 1000);
</script>
</body>
</html>`
