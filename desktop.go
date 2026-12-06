package main

// desktopUI 是一个最简的桌面窗口抽象：Run 阻塞到窗口关闭，Terminate 可以从
// 其它 goroutine 调用（用于响应 Ctrl+C）。
type desktopUI interface {
	Run()
	Terminate()
}

func desktopTitle() string { return "DreamBot · 影帝评选" }

// desktopIconID 是嵌进 exe 的图标资源 ID（见 rsrc 生成参数）。
const desktopIconID uint = 1
