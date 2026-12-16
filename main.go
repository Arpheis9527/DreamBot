//go:build !androidlib

package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"math/big"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"
)

var noOpen bool

func main() {
	setupStartupLog("DreamBot")
	log.SetFlags(log.Ltime)
	initConsoleUTF8()

	const defaultAddr = "127.0.0.1:8910"
	addr := flag.String("addr", defaultAddr, "监听地址（只允许本机）")
	keyfile := flag.String("keys", "", "加密密钥文件（留空自动选择）")
	rpc := flag.String("rpc", "", "指定一个 RPC（留空用内置的三个，会自动切换）")
	contract := flag.String("contract", "", "启动就连上这个合约地址")
	idle := flag.Duration("idle-lock", 10*time.Minute, "空闲多久自动上锁，0 表示不自动")
	gwei := flag.Int64("gas-price", 30, "gas 价格下限（gwei）。程序会自动跟随网络建议价，30 只是保底")
	flag.BoolVar(&noOpen, "no-open", false, "不要自动打开界面（调试用）")
	flag.BoolVar(&allowNewShifu, "allow-new-shifu", false, "允许连接星探地址与上次不同的合约（谨慎）")
	browserMode := flag.Bool("browser", false, "用系统浏览器打开页面，不创建桌面窗口")
	serverMode := flag.Bool("server", false, "服务器模式：不打开界面，按天定时自动跑")
	passwordFile := flag.String("password-file", "", "服务器模式：从这个文件读解锁口令（建议 0400）")
	dailyAt := flag.String("daily-at", "01:00", "服务器模式：每天几点自动开跑（UTC+8）")
	dailyOn := flag.Bool("daily", true, "服务器模式：启用每日定时任务")
	addKind := flag.String("add", "", "在终端里导号：master / member / derive（一条助记词派生一批）")
	masterIndex := flag.Int("master-index", -1, "单助记词模式：用第几号派生号当主号（不填=第一个）")
	groupName := flag.String("group", "", "单助记词模式：导入到这个新账号组（不存在就新建）")
	rpcOnly := flag.Bool("rpc-only", false, "只用 -rpc 指定的节点（本地 fork/测试链用，绝不回退主网）")
	verifyPassword := flag.Bool("verify-password", false, "只校验密钥文件密码，不开界面（排查用）")
	fixPending := flag.Bool("fix-pending", false, "撤回卡住的交易并重新部署（终端里输入密钥库密码）")
	forceDeploy := flag.Bool("force-deploy", false, "忽略待确认拦截，直接用链上 nonce 重新部署（终端输入密码）")
	serverCheckFlag := flag.Bool("server-check", false, "只检查服务器模式就绪状态（密钥/口令/定时），不开界面")
	noUpdateCheck := flag.Bool("no-update-check", false, "不检查 PC 版自动更新")
	tokenFile := flag.String("token-file", "", "把本地接口 token 写到这个文件（总控用）")
	tokenOverride := flag.String("token", "", "固定本地接口 token（总控用；留空自动生成）")
	changePassword := flag.Bool("change-password", false, "备份所有账号组并用新口令重新加密（不开界面）")
	reencrypt := flag.Bool("reencrypt", false, "把拖进来的密钥文件用新密码生成新文件（源文件不动，不开界面）")
	dataRootFlag := flag.String("data-root", "", "-change-password 用：账号组根目录（默认由 -keys 推导）")
	flag.Parse()

	if *reencrypt {
		if err := runReencrypt(flag.Args()); err != nil {
			fmt.Println("\n失败：", err)
			os.Exit(1)
		}
		return
	}

	if *changePassword {
		root := *dataRootFlag
		if root == "" {
			if *keyfile != "" {
				root = filepath.Dir(filepath.Dir(*keyfile))
			} else {
				root = "data"
			}
		}
		if err := runChangePassword(root); err != nil {
			fmt.Println("\n失败：", err)
			os.Exit(1)
		}
		return
	}


	if *serverMode {
		noOpen = true
		*browserMode = true
		*idle = 0
	}

	// 启动后自动检查更新：Windows/macOS 会提示下载安装；服务器模式与 -no-update-check 跳过。
	if !*serverMode && !*noUpdateCheck {
		go maybeCheckPCUpdate()
	}

	if *keyfile == "" {
		root := dataRoot()
		if err := migrateLegacy(root); err != nil {
			log.Printf("  旧账号迁移失败（忽略，继续）：%v", err)
		}
		*keyfile = groupVaultPath(root, startupGroup(root))
	}
	if err := initializeVaultLocation(*keyfile); err != nil {
		fallback := filepath.Join(userConfigRoot(), defaultGroupName, "keys.json")
		if filepath.Clean(fallback) == filepath.Clean(*keyfile) || userConfigRoot() == "" {
			log.Fatalf("  %v", err)
		}
		if ferr := initializeVaultLocation(fallback); ferr != nil {
			log.Fatalf("  %v（备用目录也不可用：%v）", err, ferr)
		}
		log.Printf("  程序目录不可写（%v），改用用户目录", err)
		*keyfile = fallback
	}

	absKeys, err := filepath.Abs(*keyfile)
	if err != nil {
		log.Fatal(err)
	}
	*keyfile = absKeys
	if *serverCheckFlag {
		os.Exit(serverCheck(*keyfile, *passwordFile, *dailyAt))
	}

	addMasterIndex = *masterIndex
	addGroupName = *groupName
	if *addKind != "" {
		if err := runAdd(*addKind, *keyfile); err != nil {
			log.Fatalf("  %v", err)
		}
		return
	}

	releaseSystem, err := lockSystem(*keyfile)
	if err != nil {
		log.Fatal(err)
	}
	defer releaseSystem()

	rpcs := delegationRPCs[:]
	if *rpc != "" {
		if *rpcOnly {
			// 测试链模式：只用本地节点，且委托核验也只看它，避免误打主网。
			// 单节点无法满足"双节点交叉核验"，这里用同一节点两次作为见证（仅本地 fork 用）。
			rpcs = []string{*rpc}
			verifyRPCsOverride = []string{*rpc, *rpc}
			testMode = true
			chainDialTimeout = 15 * time.Second
			chainCallTimeout = 12 * time.Second
		} else {
			rpcs = append([]string{*rpc}, rpcs...)
		}
	} else if *rpcOnly {
		log.Fatalf("  -rpc-only 需要同时指定 -rpc")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	chain := NewChain(rpcs, mainnetChainID)
	if *gwei < 1 {
		log.Fatalf("  gas 价格下限必须大于 0，你给的是 %d", *gwei)
	}
	chain.SetGasPrice(new(big.Int).Mul(big.NewInt(*gwei), big.NewInt(1e9)))

	ks := NewKeystore(*keyfile, *idle)
	if err := ks.Load(); err != nil {
		log.Fatalf("  读密钥文件失败：%v", err)
	}
	if *fixPending {
		fmt.Print("请输入这个密钥文件的密码：")
		pw, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Println()
		if err != nil {
			fmt.Println("读取密码失败：", err)
			os.Exit(1)
		}
		if err := ks.Unlock(string(pw)); err != nil {
			fmt.Println("❌ 密码不正确：", err)
			os.Exit(2)
		}
		os.Exit(runFixPending(ctx, chain, ks, *keyfile))
	}
	if *forceDeploy {
		fmt.Print("请输入这个密钥文件的密码：")
		pw, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Println()
		if err != nil {
			fmt.Println("读取密码失败：", err)
			os.Exit(1)
		}
		if err := ks.Unlock(string(pw)); err != nil {
			fmt.Println("❌ 密码不正确：", err)
			os.Exit(2)
		}
		os.Exit(runForceDeploy(ctx, chain, ks, *keyfile))
	}
	if *verifyPassword {
		fmt.Print("请输入这个密钥文件的密码：")
		pw, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Println()
		if err != nil {
			fmt.Println("读取密码失败：", err)
			os.Exit(1)
		}
		if err := ks.Unlock(string(pw)); err != nil {
			fmt.Println("❌ 密码不正确：", err)
			os.Exit(2)
		}
		fmt.Printf("✅ 密码正确，账号数：%d\n", len(ks.Seats()))
		return
	}
	st := NewState()

	st.Set(func(v *View) { v.GasPrice = chain.GasPrice().String() })
	run := NewRunner(chain, ks, st)
	batch := NewBatch(run, st)

	srv, err := NewServer(ks, st, run, batch, chain)
	if err != nil {
		log.Fatalf("  起服务失败：%v", err)
	}
	if strings.TrimSpace(*tokenOverride) != "" {
		srv.token = strings.TrimSpace(*tokenOverride)
	}
	if *tokenFile != "" {
		if err := atomicPrivateWrite(*tokenFile, []byte(srv.Token())); err != nil {
			log.Printf("  写 token 文件失败：%v", err)
		}
	}

	handler := srv.Handler()

	explicit := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "addr" {
			explicit = true
		}
	})
	listen := ListenAuto
	if explicit {
		listen = Listen
	}
	ln, err := listen(*addr)
	if err != nil {
		log.Fatalf("  %v", err)
	}

	log.Printf("  密钥文件  %s%s", *keyfile, existsNote(ks.Exists()))
	log.Printf("  环境      %s · chainId %d", Mainnet.Label, mainnetChainID)
	url := "http://" + ln.Addr().String() + "/?t=" + srv.Token()
	// 服务器模式不打印含访问令牌的完整 URL（journald 日志可能被面板/运维工具读取）；
	// 桌面模式的分享提示保持原样。
	if !*serverMode && (noOpen || term.IsTerminal(int(os.Stderr.Fd()))) {
		log.Printf("  分享启动日志或截图前，请遮住完整登录链接（含访问令牌）：\n    %s", url)
	}
	if exe, err := os.Executable(); err == nil && !*serverMode {
		if serr := ensureDesktopShortcut(exe); serr != nil {
			log.Printf("  桌面快捷方式创建失败（不影响使用）：%v", serr)
		}
	}

	srv.startContract = *contract

	go srv.WatchStuckBusy(ctx)

	// 启动时整理已有收益表：去重 + 合计 + 生成总表
	go func() {
		root := filepath.Dir(filepath.Dir(filepath.Dir(*keyfile)))
		if root != "" && root != "." {
			time.Sleep(2 * time.Second)
			_ = rebuildStatsFiles(root)
		}
	}()

	// 桌面/测试环境也可以带口令文件启动，省掉手动解锁
	if *passwordFile != "" && !*serverMode {
		if b, err := os.ReadFile(*passwordFile); err == nil {
			if pw := strings.TrimSpace(string(b)); pw != "" {
				if err := srv.UnlockAtStartup(pw); err != nil {
					log.Printf("口令文件自动解锁失败：%v", err)
				} else {
					log.Printf("已用口令文件自动解锁")
				}
			}
		}
	}

	// 测试模式：链上没有合约时自动部署，免去每次新 fork 手动点
	if *rpcOnly && *passwordFile != "" {
		go func() {
			time.Sleep(3 * time.Second)
			dctx, dcancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer dcancel()
			srv.AutoDeployForTest(dctx)
		}()
	}

		if *serverMode {
		log.Printf("  服务器模式：%s；定时 %s（UTC+8）", serverReadinessLine(*keyfile, *passwordFile), *dailyAt)
		if err := srv.EnableServerMode(ctx, *passwordFile, *dailyAt, *dailyOn); err != nil {
			log.Printf("  服务器模式初始化失败：%v", err)
		}
	}

		if *serverMode {
		// 部署工具通过 SSH 读这个文件调本地接口，不用在命令行里带 token。
		tokenPath := filepath.Join(filepath.Dir(*keyfile), ".token")
		if err := atomicPrivateWrite(tokenPath, []byte(srv.Token())); err != nil {
			log.Printf("  写 token 文件失败：%v", err)
		}
	}

	go run.pollEvery(ctx, 10*time.Second)
	if !*serverMode {
		go ks.AutoLockLoop(ctx, func(d time.Duration) {
			st.Logf("warn", "空闲 %s，已自动上锁 —— 私钥已从内存清除", d.Round(time.Minute))
		}, func() func() {
			if !st.TryBusy("自动锁定") {
				return nil
			}
			return st.Idle
		})
	}

	httpSrv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      6 * time.Minute,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	go func() {
		if err := httpSrv.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Printf("  服务退出：%v", err)
		}
	}()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)

	shutdown := func() {
		log.Printf("  正在退出，清掉内存里的私钥")
		st.Close()
		batch.Stop()
		cancel()
		ks.Lock()
		sctx, scancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer scancel()
		_ = httpSrv.Shutdown(sctx)
	}

	if !noOpen && !*browserMode && desktopSupported() {
		ui, uiErr := newDesktopUI(url, desktopTitle(), desktopIconID, webviewDataDir(*keyfile))
		if uiErr == nil {
			go func() {
				<-sig
				ui.Terminate()
			}()
			ui.Run()
			shutdown()
			return
		}
		log.Printf("  原生窗口启动失败（%v），改用浏览器", uiErr)
		go openBrowser(url)
	} else if !noOpen {
		go openBrowser(url)
	}

	<-sig
	shutdown()
}

func existsNote(ok bool) string {
	if ok {
		return ""
	}
	return "（还不存在，导入第一个号时创建）"
}
