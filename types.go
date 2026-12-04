package main

// 包类型
const (
	KindData = iota
	KindAck
	KindCommand
	KindReport
)

var kindName = []string{"data", "ack", "command", "report"}

// 节点类型
const (
	Buoy = iota
	Boat
	Satellite
	Shore
)

var typeName = []string{"buoy", "boat", "satellite", "shore"}

// Hop 记录包经过的一跳
type Hop struct {
	Node int `json:"node"`
	T    int `json:"t"`
}

// Packet 一个数据包(或它的一个副本)
type Packet struct {
	ID      int64
	Copy    int
	Kind    int
	Src     int
	Dst     int
	Size    int // 字节
	Prio    int // 0低 1普通 2高
	Created int // 创建时刻(分钟)
	TTL     int // 生存期(分钟)
	Tickets int // 剩余复制额度(>1才允许再复制)
	Path    []Hop
	Cmd     string
	AckFor  int64 // 回执对应的原始数据包 ID
}

// Contact 一次接触机会
type Contact struct {
	A, B    int
	Start   int
	End     int
	BW      float64 // 字节/分钟
	Planned bool    // 是否在接触计划内
}

// LearnedContact 从反复偶遇中学到的周期性接触
type LearnedContact struct {
	Peer     int
	Weekday  int
	Hour     int
	Conf     float64 // 置信度
	Misses   int     // 预计落空次数
	Hits     int
	NextFrom int // 当前预计窗口
	NextTo   int
	HitThis  bool
}

// Node 网络节点:浮标/船/卫星/岸站
type Node struct {
	ID   int
	Typ  int
	Name string

	Buffer []*Packet

	// 电量模型(仅浮标有意义)
	Batt     float64
	Cap      float64
	SolarEff float64

	Cluster int

	// 数据产生节奏
	NextGen      int
	GenEvery     int
	RateMul      float64
	RateMulUntil int

	// PRoPHET 送达概率估计
	Pred     map[int]float64
	PredLast int

	// 偶遇学习
	EncCount map[[3]int]int // (peer, weekday, hour) -> 次数
	Learned  []*LearnedContact

	// 卫星/船:见过(收过)的包 ID,避免重复接收同一副本
	Seen map[int64]bool

	// 统计
	Generated int
	Acked     int

	// 采样曲线(每小时一个点)
	BattCurve []float64
	DefCurve  []float64 // 因低电被推迟的字节量
	DefBytes  int64     // 累计推迟事件字节量
}
