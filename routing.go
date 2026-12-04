package main

import (
	"container/heap"
	"math"
	"sort"
)

// ---------- 计划路由:时序 Dijkstra ----------

type pqItem struct{ node, t int }
type pq []pqItem

func (h pq) Len() int            { return len(h) }
func (h pq) Less(i, j int) bool  { return h[i].t < h[j].t }
func (h pq) Swap(i, j int)       { h[i], h[j] = h[j], h[i] }
func (h *pq) Push(x interface{}) { *h = append(*h, x.(pqItem)) }
func (h *pq) Pop() interface{} {
	old := *h
	n := len(old)
	it := old[n-1]
	*h = old[:n-1]
	return it
}

// firstUsable 在按 Start 排序的接触里找 d 时刻可用的最早一次
func firstUsable(cs []Contact, d int) (Contact, bool) {
	i := sort.Search(len(cs), func(i int) bool { return cs[i].Start >= d })
	if i > 0 && cs[i-1].End > d {
		return cs[i-1], true // 正在进行中的接触
	}
	if i < len(cs) && cs[i].End > d {
		return cs[i], true
	}
	return Contact{}, false
}

func arrival(c Contact, d int) int {
	if d <= c.Start {
		return c.End // 等到接触开始,接触结束时到达
	}
	return d + 1 // 接触进行中,下一分钟即达
}

// nextOccurrence 计算 (weekday,hour) 在 after 之后的下一次出现(分钟)
func nextOccurrence(weekday, hour, after int) int {
	day := after / 1440
	for {
		if day%7 == weekday {
			t := day*1440 + hour*60
			if t >= after {
				return t
			}
		}
		day++
	}
}

// dijkstra 从 src 在 t0 之后出发,算到所有节点的最早到达时刻与第一跳
func (s *Sim) dijkstra(src, t0 int) (first, eta map[int]int) {
	const INF = math.MaxInt32
	n := len(s.Nodes)
	dist := make([]int, n)
	fh := make([]int, n)
	for i := range dist {
		dist[i] = INF
		fh[i] = -1
	}
	dist[src] = t0
	h := &pq{{src, t0}}
	for h.Len() > 0 {
		it := heap.Pop(h).(pqItem)
		u, d := it.node, it.t
		if d > dist[u] || d >= s.Horizon {
			continue
		}
		// 计划内接触
		for peer, cs := range s.planAdj[u] {
			c, ok := firstUsable(cs, d)
			if !ok {
				continue
			}
			arr := arrival(c, d)
			if arr < dist[peer] {
				dist[peer] = arr
				if u == src {
					fh[peer] = peer
				} else {
					fh[peer] = fh[u]
				}
				heap.Push(h, pqItem{peer, arr})
			}
		}
		// 学到的偶遇(置信度够高才参与路线计算)
		for _, lc := range s.Nodes[u].Learned {
			if lc.Conf < 0.5 {
				continue
			}
			st := nextOccurrence(lc.Weekday, lc.Hour, d)
			if st >= s.Horizon {
				continue
			}
			arr := st + 60 // 预计窗口中点
			if arr < dist[lc.Peer] {
				dist[lc.Peer] = arr
				if u == src {
					fh[lc.Peer] = lc.Peer
				} else {
					fh[lc.Peer] = fh[u]
				}
				heap.Push(h, pqItem{lc.Peer, arr})
			}
		}
	}
	first, eta = map[int]int{}, map[int]int{}
	for i := 0; i < n; i++ {
		if dist[i] < INF && i != src {
			first[i] = fh[i]
			eta[i] = dist[i]
		}
	}
	return first, eta
}

// nextHop 计划中的下一跳和预计送达时间(按当前时刻计算,缓存最近一次)
func (s *Sim) nextHop(src, dst, t int) (int, int, bool) {
	rc := s.routeCache[src]
	if rc == nil || rc.block != t || rc.epoch != s.LearnEpoch {
		f, e := s.dijkstra(src, t)
		rc = &srcRoutes{block: t, epoch: s.LearnEpoch, next: f, eta: e}
		s.routeCache[src] = rc
	}
	nh, ok1 := rc.next[dst]
	eta, ok2 := rc.eta[dst]
	if !ok1 || !ok2 || nh < 0 {
		return 0, 0, false
	}
	return nh, eta, true
}

// satFor 服务某个浮标的卫星
func (s *Sim) satFor(buoy int) int {
	if buoy >= 325 && buoy <= 328 {
		return buoy
	}
	return 325 + buoy%4
}

// isPlannedPair 当前 u-v 接触是否在计划内
func (s *Sim) isPlannedPair(u, v, t int) bool {
	for _, c := range s.planAdj[u][v] {
		if c.Start <= t && t < c.End {
			return true
		}
	}
	return false
}

// learnedConf 节点对某个 peer 学到的最高置信度(0 表示没学到)
func (n *Node) learnedConf(peer int) float64 {
	best := 0.0
	for _, lc := range n.Learned {
		if lc.Peer == peer && lc.Conf > best {
			best = lc.Conf
		}
	}
	return best
}

// nextSatPass 浮标下一次计划内卫星过顶
func (s *Sim) nextSatPass(buoy, t int) int {
	ps := s.satPass[buoy]
	i := sort.Search(len(ps), func(i int) bool { return ps[i] >= t })
	if i < len(ps) {
		return ps[i]
	}
	return math.MaxInt32
}

// ---------- 包选择 ----------

type cand struct {
	p    *Packet
	copy bool
}

func (s *Sim) selectPackets(u, v, t int) []cand {
	un := s.Nodes[u]
	vn := s.Nodes[v]
	var out []cand

	// 集群内电量汇集:电量偏低的浮标把发往岸站的数据交给电量充足、
	// 即将过顶的邻居代发,省下自己的发射电;汇集者没电时换下一个
	if s.Mode != "direct" && un.Typ == Buoy && vn.Typ == Buoy && un.Cluster == vn.Cluster {
		np := s.nextSatPass(v, t)
		if un.Batt < 1500 && vn.Batt > LowThresh && vn.Batt > un.Batt*1.2 &&
			np < s.nextSatPass(u, t) && np-t <= 180 {
			for _, p := range un.Buffer {
				if p.Dst == s.shoreID && (p.Kind == KindData || p.Kind == KindReport) {
					out = append(out, cand{p, false})
				}
			}
			return out
		}
	}

	switch s.Mode {
	case "direct":
		// 基线:只在卫星过顶时直发,船不参与
		for _, p := range un.Buffer {
			switch {
			case un.Typ == Buoy && vn.Typ == Satellite && p.Dst == s.shoreID:
				out = append(out, cand{p, false})
			case un.Typ == Satellite && vn.Typ == Shore && p.Dst == s.shoreID:
				out = append(out, cand{p, false})
			case un.Typ == Shore && vn.Typ == Satellite && p.Dst != s.shoreID && s.satFor(p.Dst) == v:
				// 只交给服务目的浮标的那颗卫星
				out = append(out, cand{p, false})
			case un.Typ == Satellite && vn.Typ == Buoy && p.Dst == v:
				out = append(out, cand{p, false})
			}
		}
	case "plan":
		// 卸货给船的积极程度,取决于对这个接触的了解:
		// 学到的规律偶遇(置信≥0.5)最积极,计划内其次,完全偶遇最保守
		offloadThresh := math.MaxInt32
		if vn.Typ == Boat && un.Typ == Buoy {
			offloadThresh = 6400
			if s.isPlannedPair(u, v, t) {
				offloadThresh = 3200
			}
			if un.learnedConf(v) >= 0.5 {
				offloadThresh = 1600
			}
		}
		backlog := 0
		if vn.Typ == Boat && un.Typ == Buoy {
			for _, p := range un.Buffer {
				if p.Dst == s.shoreID {
					backlog += p.Size
				}
			}
		}
		for _, p := range un.Buffer {
			switch {
			case p.Dst == v:
				// 到达最后一跳(含卫星→浮标的回执/指令、船→岸站)
				out = append(out, cand{p, false})
			case vn.Typ == Satellite && un.Typ == Buoy && p.Dst == s.shoreID:
				// 计划内卫星过顶,直接上行
				out = append(out, cand{p, false})
			case un.Typ == Shore && vn.Typ == Satellite && p.Dst != s.shoreID && s.satFor(p.Dst) == v:
				// 岸站按计划只交给服务目的浮标的那颗卫星
				out = append(out, cand{p, false})
			case vn.Typ == Boat && un.Typ == Buoy && p.Dst == s.shoreID && backlog > offloadThresh:
				// 卫星链路拥塞,把最旧的积压卸给路过的船
				out = append(out, cand{p, false})
				backlog -= p.Size
			}
		}
	case "prophet":
		for _, p := range un.Buffer {
			if p.Dst == v {
				out = append(out, cand{p, false})
				continue
			}
			if vn.Seen[p.ID] {
				continue // 对方带过的包不再重复给
			}
			better := s.pred(v, p.Dst, t) > s.pred(u, p.Dst, t)+0.02
			switch {
			case p.Tickets > 1 && better:
				// 对方估计更高 → 复制一份,受份数上限约束
				out = append(out, cand{p, true})
			case p.Tickets <= 1 && better && vn.Typ == Boat:
				// 额度耗尽 → 不复制,最后一份可移交给船(不占卫星上行;浮标永远遇不到岸站,不能干等)
				out = append(out, cand{p, false})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].p.Prio != out[j].p.Prio {
			return out[i].p.Prio > out[j].p.Prio
		}
		return out[i].p.Created < out[j].p.Created
	})
	return out
}

// ---------- PRoPHET 送达概率估计 ----------

var ageTable [721]float64

func init() {
	f := 1.0
	for i := 0; i <= 720; i++ {
		ageTable[i] = f
		f *= 0.998 // 每小时衰减
	}
}

func (s *Sim) agePred(n *Node, t int) {
	k := (t - n.PredLast) / 60
	if k <= 0 {
		return
	}
	if k > 720 {
		k = 720
	}
	f := ageTable[k]
	for d := range n.Pred {
		n.Pred[d] *= f
	}
	n.PredLast = t
}

func (s *Sim) pred(node, dst, t int) float64 {
	if node == dst {
		return 1
	}
	n := s.Nodes[node]
	s.agePred(n, t)
	return n.Pred[dst]
}

// prophetEncounter 相遇时:直连概率上升、随时间衰减、经中间节点传递
func (s *Sim) prophetEncounter(u, v, t int) {
	un, vn := s.Nodes[u], s.Nodes[v]
	s.agePred(un, t)
	s.agePred(vn, t)
	// 直连更新
	un.Pred[v] = un.Pred[v] + (1-un.Pred[v])*0.5
	// 传递更新(max 形式):经 v 认识 v 认识的人
	puv := un.Pred[v]
	for dst, pv := range vn.Pred {
		if dst == u {
			continue
		}
		if est := puv * pv * 0.25; est > un.Pred[dst] {
			un.Pred[dst] = est
		}
	}
}

// ---------- 偶遇学习 ----------
// 每个节点只记录自己亲身参与的偶遇并自行验证(命中/落空);
// 节点相遇时会交换这类知识,因此路由计算可以使用各节点学到的规律。

func (s *Sim) learnEncounter(u, peer, t int) {
	n := s.Nodes[u]
	wd := (t / 1440) % 7
	hr := (t / 60) % 24
	key := [3]int{peer, wd, hr}
	n.EncCount[key]++
	// 命中已学到的预计窗口
	for _, lc := range n.Learned {
		if lc.Peer == peer && t >= lc.NextFrom-30 && t <= lc.NextTo+30 {
			lc.Hits++
			lc.HitThis = true
			lc.Conf = math.Min(1, lc.Conf+0.2)
		}
	}
	// 同一 (对方,星期,小时) 出现 3 次 → 识别为规律偶遇
	if n.EncCount[key] == 3 {
		from, to := weekWindow(wd, hr, t)
		n.Learned = append(n.Learned, &LearnedContact{
			Peer: peer, Weekday: wd, Hour: hr, Conf: 0.6,
			NextFrom: from, NextTo: to,
		})
		s.LearnEpoch++
	}
}

func weekWindow(wd, hr, after int) (int, int) {
	t := nextOccurrence(wd, hr, after)
	return t - 30, t + 90
}

// checkLearned 预计窗口过了没遇上 → 置信度下降,落空太多就不再相信
func (s *Sim) checkLearned(n *Node, t int) {
	if len(n.Learned) == 0 {
		return
	}
	kept := n.Learned[:0]
	for _, lc := range n.Learned {
		if t > lc.NextTo {
			if lc.HitThis {
				lc.HitThis = false
			} else {
				lc.Misses++
				lc.Conf -= 0.15
			}
			lc.NextFrom, lc.NextTo = weekWindow(lc.Weekday, lc.Hour, t)
			if lc.Conf < 0.3 {
				s.LearnEpoch++
				continue // 不再相信,丢弃
			}
		}
		kept = append(kept, lc)
	}
	n.Learned = kept
}
