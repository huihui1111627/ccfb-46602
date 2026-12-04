package main

import "flag"

func main() {
	mode := flag.String("mode", "serve", "serve | bench")
	router := flag.String("router", "plan", "direct | plan | prophet")
	inaccurate := flag.Bool("inaccurate", false, "实际世界偏离接触计划")
	seed := flag.Int64("seed", 42, "固定随机种子")
	port := flag.Int("port", 8080, "HTTP 端口")
	speed := flag.Int("speed", 30, "每 50ms 推进的模拟分钟数")
	days := flag.Int("days", 30, "模拟天数")
	flag.Parse()

	if *mode == "bench" {
		runBench(*seed, *days)
		return
	}
	r := &Runner{
		Seed: *seed, Mode: *router, Inaccurate: *inaccurate,
		Days: *days, Speed: *speed,
	}
	r.Sim = NewSim(*seed, *router, *inaccurate, *days)
	go r.loop()
	serveHTTP(r, *port)
}
