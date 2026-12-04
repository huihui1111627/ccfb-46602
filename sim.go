package main

import (
	"fmt"
	"math"
	"math/rand"
	"sort"
)

const (
	LowThresh = 600.0 // 低电阈值:低于它只发高优先级
	BattCap   = 3000.0
	SolarMax  = 6.0 // 正午每 tick 充电量
	IdleDrain = 0.9 // 每 tick 待机耗电
)

type Metrics struct {
	Generated    int
	Delivered    int
	Expired      int
	CopiesMade   int
	WastedCopies int
	StoragePeak  int // 字节
	AckSent      int
	AckDel       int
	CmdSent      int
	CmdDel       int
	RepDel       int
}

type PktInfo struct {
	ID         int64
	Kind       int
	Src, Dst   int
	Created    int
	Status     string // transit / delivered / expired
	DeliveredT int
	Path       []Hop
	Copies     int
}

type activeContact struct {
	c      Contact
	remain float64 // 本次接触剩余可传字节(整个接触期间累计)
}

type srcRoutes struct {
	block, epoch int
	next, eta    map[int]int
}

type Sim struct {
	Mode       string // direct | plan | prophet
	Inaccurate bool
	Now        int
	Horizon    int // 总分钟数
	Nodes    []*Node
	Contacts []Contact // 实际发生的接触,按 Start 排序
	nextIdx  int
	active   []activeContact

	planAdj  map[int]map[int][]Contact // 计划路由用的邻接表(含学到的偶遇)
	satPass  map[int][]int             // 浮标 -> 计划内卫星过顶时刻(升序)
	shoreID  int
	satIDs   []int

	routeCache map[int]*srcRoutes
	LearnEpoch int

	pkt          map[int64]*PktInfo
	expiredIDs   []int64
	deliveredIDs []int64
	lat          []int

	m Metrics

	txSat  int // 发给卫星的次数
	txBoat int // 发给船的次数
	txBuoy int // 发给浮标的次数

	expiredByKind [4]int

	nextID int64
	rng    *rand.Rand
}

func newNode(id, typ int, name string) *Node {
	return &Node{
		ID: id, Typ: typ, Name: name,
		Pred:     map[int]float64{},
		EncCount: map[[3]int]int{},
		Seen:     map[int64]bool{},
		RateMul:  1,
	}
}

// NewSim 用固定种子生成一个月的世界:300 浮标、3 补给船、22 渔船、4 卫星、1 岸站
func NewSim(seed int64, mode string, inaccurate bool, days int) *Sim {
	rng := rand.New(rand.NewSource(seed))
	s := &Sim{
		Mode: mode, Inaccurate: inaccurate,
		Horizon:    days * 1440,
		planAdj:    map[int]map[int][]Contact{},
		satPass:    map[int][]int{},
		routeCache: map[int]*srcRoutes{},
		pkt:        map[int64]*PktInfo{},
		rng:        rng,
	}
	horizon := s.Horizon

	// --- 节点 ---
	for i := 0; i < 300; i++ {
		n := newNode(i, Buoy, fmt.Sprintf("B%03d", i))
		n.Cap = BattCap
		n.Batt = BattCap * (0.5 + 0.5*rng.Float64())
		n.SolarEff = 0.55 + 0.4*rng.Float64()
		n.Cluster = i / 5
		n.GenEvery = 240 + rng.Intn(120) // 每 4~6 小时一包
		n.NextGen = rng.Intn(240)
		s.Nodes = append(s.Nodes, n)
	}
	for j := 0; j < 3; j++ { // 补给船(计划内)
		s.Nodes = append(s.Nodes, newNode(300+j, Boat, fmt.Sprintf("SUPPLY%d", j+1)))
	}
	for f := 0; f < 22; f++ { // 渔船(计划外)
		s.Nodes = append(s.Nodes, newNode(303+f, Boat, fmt.Sprintf("FISH%02d", f+1)))
	}
	for k := 0; k < 4; k++ {
		s.Nodes = append(s.Nodes, newNode(325+k, Satellite, fmt.Sprintf("SAT%d", k+1)))
		s.satIDs = append(s.satIDs, 325+k)
	}
	s.shoreID = 329
	s.Nodes = append(s.Nodes, newNode(329, Shore, "SHORE"))

	var planned, unplanned []Contact
	add := func(list *[]Contact, c Contact) { *list = append(*list, c) }

	// --- 集群内浮标互连(持续链路) ---
	for c := 0; c < 60; c++ {
		for a := 0; a < 5; a++ {
			for b := a + 1; b < 5; b++ {
				add(&planned, Contact{A: c*5 + a, B: c*5 + b, Start: 0, End: horizon, BW: 2000, Planned: true})
			}
		}
	}
	// --- 卫星过顶(计划内):每浮标每天 2 次,每次 8 分钟 ---
	for i := 0; i < 300; i++ {
		sat := 325 + i%4
		off1 := rng.Intn(720)
		off2 := 720 + rng.Intn(720)
		for d := 0; d < days; d++ {
			for _, off := range []int{off1, off2} {
				st := d*1440 + off
				if st+8 <= horizon {
					add(&planned, Contact{A: i, B: sat, Start: st, End: st + 8, BW: 400, Planned: true})
					s.satPass[i] = append(s.satPass[i], st)
				}
			}
		}
	}
	// --- 卫星-岸站(计划内):每 90 分钟一圈 ---
	for k := 0; k < 4; k++ {
		for st := k * 20; st+10 <= horizon; st += 90 {
			add(&planned, Contact{A: 325 + k, B: 329, Start: st, End: st + 10, BW: 1e6, Planned: true})
		}
	}
	// --- 补给船(计划内):每周巡访本海区 10 个浮标,周日回港 ---
	for j := 0; j < 3; j++ {
		ship := 300 + j
		for w := 0; w*7 < days; w++ {
			day := w*7 + (j*2)%7
			for k := 0; k < 10; k++ {
				buoy := j*100 + (k*10+j*3)%100
				st := day*1440 + (6+k)*60
				if day < days && st+40 <= horizon {
					add(&planned, Contact{A: ship, B: buoy, Start: st, End: st + 40, BW: 300, Planned: true})
				}
			}
			pd := w*7 + 6
			st := pd*1440 + 18*60
			if pd < days && st+240 <= horizon {
				add(&planned, Contact{A: ship, B: 329, Start: st, End: st + 240, BW: 1e6, Planned: true})
			}
		}
	}
	// --- 渔船规律性偶遇(计划外):每船 3 个固定浮标,每周固定星期固定小时 ---
	for f := 0; f < 22; f++ {
		boat := 303 + f
		for k := 0; k < 3; k++ {
			buoy := rng.Intn(300)
			wd := rng.Intn(7)
			hr := 5 + rng.Intn(12)
			for w := 0; w*7+wd < days; w++ {
				st := (w*7+wd)*1440 + hr*60
				if st+30 <= horizon {
					add(&unplanned, Contact{A: boat, B: buoy, Start: st, End: st + 30, BW: 250})
				}
			}
		}
		// 随机偶遇:每天 4 次
		for d := 0; d < days; d++ {
			for k := 0; k < 4; k++ {
				buoy := rng.Intn(300)
				st := d*1440 + rng.Intn(1440)
				if st+30 <= horizon {
					add(&unplanned, Contact{A: boat, B: buoy, Start: st, End: st + 30, BW: 250})
				}
			}
		}
		// 回港(计划外):每周固定星期固定时间回港一次
		portWd := f % 7
		portHr := 17 + f%4
		for w := 0; w*7+portWd < days; w++ {
			st := (w*7+portWd)*1440 + portHr*60
			if st+180 <= horizon {
				add(&unplanned, Contact{A: boat, B: 329, Start: st, End: st + 180, BW: 1e6})
			}
		}
	}

	// --- 计划不准时:实际世界丢掉一部分计划接触 ---
	rng2 := rand.New(rand.NewSource(seed + 999))
	realized := unplanned
	for _, c := range planned {
		if inaccurate {
			isBoat := (c.A >= 300 && c.A <= 324) || (c.B >= 300 && c.B <= 324)
			isSat := (c.A >= 325 && c.A <= 328) || (c.B >= 325 && c.B <= 328)
			if isBoat && rng2.Float64() < 0.4 {
				continue // 40% 的船接触没有发生
			}
			if isSat && rng2.Float64() < 0.1 {
				continue // 10% 的卫星过顶失败
			}
		}
		realized = append(realized, c)
	}
	sort.Slice(realized, func(i, j int) bool { return realized[i].Start < realized[j].Start })
	s.Contacts = realized

	// 计划邻接表(双向),路由只看计划,不看实际
	for _, c := range planned {
		if s.planAdj[c.A] == nil {
			s.planAdj[c.A] = map[int][]Contact{}
		}
		s.planAdj[c.A][c.B] = append(s.planAdj[c.A][c.B], c)
		if s.planAdj[c.B] == nil {
			s.planAdj[c.B] = map[int][]Contact{}
		}
		s.planAdj[c.B][c.A] = append(s.planAdj[c.B][c.A], c)
	}
	for u := range s.planAdj {
		for p := range s.planAdj[u] {
			cs := s.planAdj[u][p]
			sort.Slice(cs, func(i, j int) bool { return cs[i].Start < cs[j].Start })
			s.planAdj[u][p] = cs
		}
	}
	for i := range s.satPass {
		sort.Ints(s.satPass[i])
	}
	return s
}

func (s *Sim) mkPacket(kind, src, dst, size, prio, ttl, tickets int, cmd string) *Packet {
	s.nextID++
	p := &Packet{
		ID: s.nextID, Kind: kind, Src: src, Dst: dst, Size: size, Prio: prio,
		Created: s.Now, TTL: ttl, Tickets: tickets, Cmd: cmd,
		Path: []Hop{{src, s.Now}},
	}
	s.pkt[p.ID] = &PktInfo{ID: p.ID, Kind: kind, Src: src, Dst: dst, Created: s.Now, Status: "transit", Copies: 1}
	return p
}

// Step 推进一个模拟分钟
func (s *Sim) Step() {
	t := s.Now
	if t >= s.Horizon {
		return
	}

	// 1. 能量:太阳能充电 + 待机耗电
	for _, n := range s.Nodes {
		if n.Typ != Buoy {
			continue
		}
		x := float64(t%1440) / 60.0
		if x >= 6 && x < 18 {
			n.Batt += SolarMax * n.SolarEff * math.Sin(math.Pi*(x-6)/12)
		}
		n.Batt -= IdleDrain
		if n.Batt > n.Cap {
			n.Batt = n.Cap
		}
		if n.Batt < 0 {
			n.Batt = 0
		}
	}

	// 2. 浮标产生数据
	for _, n := range s.Nodes {
		if n.Typ != Buoy {
			continue
		}
		if t > n.RateMulUntil {
			n.RateMul = 1
		}
		if t == n.NextGen {
			prio := 1
			if s.rng.Float64() < 0.1 {
				prio = 2
			}
			size := 1500 + s.rng.Intn(1500)
			p := s.mkPacket(KindData, n.ID, s.shoreID, size, prio, 10*1440, 4, "")
			n.Buffer = append(n.Buffer, p)
			n.Generated++
			s.m.Generated++
			iv := float64(n.GenEvery) / n.RateMul
			n.NextGen = t + int(iv) + s.rng.Intn(30)
		}
	}

	// 3. 岸站下发指令(台风期间调高采样频率)
	if t == 10*1440 {
		for b := 0; b < 30; b++ {
			p := s.mkPacket(KindCommand, s.shoreID, b, 80, 2, 3*1440, 3, "ratemul:4:7200")
			s.Nodes[s.shoreID].Buffer = append(s.Nodes[s.shoreID].Buffer, p)
			s.m.CmdSent++
		}
	}
	if t == 18*1440 {
		for b := 150; b < 160; b++ {
			p := s.mkPacket(KindCommand, s.shoreID, b, 80, 2, 3*1440, 3, "ratemul:2:2880")
			s.Nodes[s.shoreID].Buffer = append(s.Nodes[s.shoreID].Buffer, p)
			s.m.CmdSent++
		}
	}

	// 4. 激活新接触
	for s.nextIdx < len(s.Contacts) && s.Contacts[s.nextIdx].Start <= t {
		c := s.Contacts[s.nextIdx]
		s.nextIdx++
		s.onContactStart(c)
		s.active = append(s.active, activeContact{c: c, remain: c.BW * float64(c.End-c.Start)})
	}
	// 清理已结束接触
	if t%60 == 0 && len(s.active) > 0 {
		kept := s.active[:0]
		for _, ac := range s.active {
			if ac.c.End > t {
				kept = append(kept, ac)
			}
		}
		s.active = kept
	}

	// 5. 接触上传输
	for i := range s.active {
		ac := &s.active[i]
		if ac.c.End <= t {
			continue
		}
		persistent := ac.c.End-ac.c.Start > 10000
		if persistent {
			if t%10 != 0 {
				continue // 持续链路每 10 tick 处理一次
			}
			s.transfer(ac.c.A, ac.c.B, t, ac.c.BW*10)
			s.transfer(ac.c.B, ac.c.A, t, ac.c.BW*10)
			continue
		}
		// 全双工:两个方向各有独立预算,总额 = 带宽×时长,首个 tick 用完即止
		s.transfer(ac.c.A, ac.c.B, t, ac.remain)
		s.transfer(ac.c.B, ac.c.A, t, ac.remain)
		ac.remain = 0
	}

	// 6. 过期丢弃
	if t%10 == 0 {
		for _, n := range s.Nodes {
			if len(n.Buffer) == 0 {
				continue
			}
			kept := n.Buffer[:0]
			for _, p := range n.Buffer {
				if t > p.Created+p.TTL {
					s.expire(p)
				} else {
					kept = append(kept, p)
				}
			}
			n.Buffer = kept
		}
	}

	// 7. 每小时采样:电量曲线、推迟量、存储峰值
	if t%60 == 0 {
		total := 0
		for _, n := range s.Nodes {
			if n.Typ == Buoy {
				n.BattCurve = append(n.BattCurve, n.Batt)
				def := 0
				if n.Batt < LowThresh {
					for _, p := range n.Buffer {
						if p.Prio < 2 {
							def += p.Size
						}
					}
				}
				n.DefCurve = append(n.DefCurve, float64(def))
			}
			if n.Typ != Shore {
				for _, p := range n.Buffer {
					total += p.Size
				}
			}
		}
		if total > s.m.StoragePeak {
			s.m.StoragePeak = total
		}
	}

	// 8. 偶遇学习:检查预计是否落空
	if t%30 == 0 {
		for _, n := range s.Nodes {
			s.checkLearned(n, t)
		}
	}

	s.Now++
}

func (s *Sim) onContactStart(c Contact) {
	if !c.Planned {
		s.learnEncounter(c.A, c.B, c.Start)
		s.learnEncounter(c.B, c.A, c.Start)
	}
	// PRoPHET 相遇更新
	s.prophetEncounter(c.A, c.B, c.Start)
	s.prophetEncounter(c.B, c.A, c.Start)
}

func sendCostPerByte(peerTyp int) float64 {
	if peerTyp == Satellite {
		return 0.05
	}
	return 0.02
}

func (s *Sim) transfer(u, v, t int, budget float64) float64 {
	un := s.Nodes[u]
	if len(un.Buffer) == 0 {
		return budget
	}
	lowBatt := un.Typ == Buoy && un.Batt < LowThresh
	saveBatt := un.Typ == Buoy && un.Batt < 1500 // 电量偏低,停止复制式散发
	cands := s.selectPackets(u, v, t)
	for _, cd := range cands {
		p := cd.p
		if budget < float64(p.Size) {
			break
		}
		if lowBatt && p.Prio < 2 {
			un.DefBytes += int64(p.Size)
			continue
		}
		if saveBatt && cd.copy {
			un.DefBytes += int64(p.Size)
			continue
		}
		if un.Typ == Buoy {
			un.Batt -= sendCostPerByte(s.Nodes[v].Typ) * float64(p.Size)
			if un.Batt < 0 {
				un.Batt = 0
			}
		}
		budget -= float64(p.Size)
		switch s.Nodes[v].Typ {
		case Satellite:
			s.txSat++
		case Boat:
			s.txBoat++
		case Buoy:
			s.txBuoy++
		}
		s.send(u, v, p, cd.copy, t)
	}
	return budget
}

func (s *Sim) send(u, v int, p *Packet, asCopy bool, t int) {
	if asCopy {
		give := p.Tickets / 2
		if give < 1 {
			return
		}
		p.Tickets -= give
		path := make([]Hop, len(p.Path))
		copy(path, p.Path)
		child := &Packet{
			ID: p.ID, Copy: p.Copy + 1, Kind: p.Kind, Src: p.Src, Dst: p.Dst,
			Size: p.Size, Prio: p.Prio, Created: p.Created, TTL: p.TTL,
			Tickets: give, Path: path, Cmd: p.Cmd,
		}
		s.m.CopiesMade++
		s.pkt[p.ID].Copies++
		s.receive(v, child, t)
		return
	}
	// 移动:从 u 的缓存移除
	n := s.Nodes[u]
	for i, q := range n.Buffer {
		if q == p {
			n.Buffer = append(n.Buffer[:i], n.Buffer[i+1:]...)
			break
		}
	}
	s.receive(v, p, t)
}

func (s *Sim) receive(v int, p *Packet, t int) {
	p.Path = append(p.Path, Hop{v, t})
	n := s.Nodes[v]
	if v == p.Dst {
		s.deliver(n, p, t)
		return
	}
	// 已有同一包的副本则丢弃,避免无谓膨胀
	for _, q := range n.Buffer {
		if q.ID == p.ID {
			s.m.WastedCopies++
			return
		}
	}
	// 卫星/船拒绝接收自己带过的包(反熵)
	if (n.Typ == Satellite || n.Typ == Boat) && n.Seen[p.ID] {
		s.m.WastedCopies++
		return
	}
	n.Seen[p.ID] = true
	n.Buffer = append(n.Buffer, p)
}

func (s *Sim) deliver(n *Node, p *Packet, t int) {
	info := s.pkt[p.ID]
	if info.Status == "delivered" {
		s.m.WastedCopies++ // 重复送达的冗余副本
		return
	}
	info.Status = "delivered"
	info.DeliveredT = t
	info.Path = p.Path
	s.deliveredIDs = append(s.deliveredIDs, p.ID)
	if len(s.deliveredIDs) > 300 {
		s.deliveredIDs = s.deliveredIDs[len(s.deliveredIDs)-300:]
	}
	switch p.Kind {
	case KindData:
		s.m.Delivered++
		s.lat = append(s.lat, t-p.Created)
		// 岸站回送达回执,回执同样走间歇网络回到浮标
		ack := s.mkPacket(KindAck, s.shoreID, p.Src, 30, 1, 5*1440, 2, "")
		ack.AckFor = p.ID
		s.Nodes[s.shoreID].Buffer = append(s.Nodes[s.shoreID].Buffer, ack)
		s.m.AckSent++
	case KindAck:
		s.m.AckDel++
		n.Acked++
		// 浮标据此确认送达,删掉手里可能还存着的副本,停止再复制
		kept := n.Buffer[:0]
		for _, q := range n.Buffer {
			if q.Kind == KindData && q.ID == p.AckFor {
				continue
			}
			kept = append(kept, q)
		}
		n.Buffer = kept
	case KindCommand:
		s.m.CmdDel++
		var mul float64
		var dur int
		fmt.Sscanf(p.Cmd, "ratemul:%f:%d", &mul, &dur)
		n.RateMul = mul
		n.RateMulUntil = t + dur
		// 浮标执行后回报(高优先级,不被数据积压堵住)
		rep := s.mkPacket(KindReport, n.ID, s.shoreID, 60, 2, 5*1440, 3, "ack:"+p.Cmd)
		n.Buffer = append(n.Buffer, rep)
	case KindReport:
		s.m.RepDel++
	}
}

func (s *Sim) expire(p *Packet) {
	s.expiredByKind[p.Kind]++
	info := s.pkt[p.ID]
	if info.Status == "transit" {
		info.Status = "expired"
		info.Path = p.Path
		if p.Kind == KindData {
			s.m.Expired++
		}
		s.expiredIDs = append(s.expiredIDs, p.ID)
		if len(s.expiredIDs) > 500 {
			s.expiredIDs = s.expiredIDs[len(s.expiredIDs)-500:]
		}
	}
}

// ---- 统计 ----

func (s *Sim) avgLatency() float64 {
	if len(s.lat) == 0 {
		return 0
	}
	sum := 0
	for _, l := range s.lat {
		sum += l
	}
	return float64(sum) / float64(len(s.lat)) / 60.0 // 小时
}

func (s *Sim) p95Latency() float64 {
	if len(s.lat) == 0 {
		return 0
	}
	cp := make([]int, len(s.lat))
	copy(cp, s.lat)
	sort.Ints(cp)
	return float64(cp[int(float64(len(cp))*0.95)]) / 60.0
}
