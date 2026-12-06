package main

import "flag"

// fastPlay 快速代打：跳过每轮全量结算读取，回执轮询 200ms。
// 出问题时可加 -fast-play=false 回退到旧行为。
var fastPlay = flag.Bool("fast-play", true, "快速代打：跳过每轮全量结算读取，回执轮询 200ms；出问题可加 -fast-play=false 回退")
