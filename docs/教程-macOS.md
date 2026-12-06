# DreamBot macOS 使用说明（Intel / Apple 芯片都支持）

界面和 Windows 版完全一致，只是用系统默认浏览器打开。

## 一、安装

1. 下载对应版本：
   - Intel 芯片（Mac 2020 年以前的 Intel 机型）：`DreamBot-macOS-intel.zip`
   - Apple 芯片（M1/M2/M3/M4）：`DreamBot-macOS-arm.zip`
2. 解压后得到 `DreamBot-macOS-intel` / `DreamBot-macOS-arm` 文件夹，里面有：
   ```
   DreamBot.app                程序本体
   1-导入主号.command
   2-导入子号.command
   3-派生钱包.command
   4-启动DreamBot.command
   ```
3. **第一次打开会被系统拦**（没有苹果签名）：
   - 右键 `DreamBot.app` → 打开 → 再点「打开」；
   - 如果还不行，打开终端执行：
     ```bash
     xattr -dr com.apple.quarantine ~/Downloads/DreamBot-macOS-intel
     ```
     路径换成你实际解压的位置。
4. 如果 `.command` 提示没有执行权限：
   ```bash
   cd ~/Downloads/DreamBot-macOS-intel
   chmod +x *.command DreamBot.app/Contents/MacOS/*
   ```

## 二、导入账号

1. 双击 `1-导入主号.command`：输入主号助记词/私钥、设置解锁密码（≥8 位）。
2. 小号：
   - 同一组助记词派生：先解锁主号后，在网页里「设置 → 从已保存的助记词派生钱包」，起始 1、数量 23；
   - 其他助记词/私钥：双击 `2-导入子号.command`，一行一个粘贴。
3. 双击 `4-启动DreamBot.command`（或 DreamBot.app），浏览器会打开 `http://127.0.0.1:8910/?t=...`。

> 不要刷新浏览器页面：登录 token 只在内存里，刷新后需要重新从终端打开。

## 三、后续操作

解锁之后的步骤和 Windows 教程完全一致：合约 → 委托 → 名册 → 绑定星探 + 授权 → 打局 → 收款。

要点：
- 部署合约时星探**留空 = 当前组主号**（团队业绩进主号）；
- 部署完点「检查绑定」确认全部绑到主号再开跑；
- 中奖号在设置里把“每日保活场次”设为 10，片酬才会推进释放。

## 四、自动更新

- macOS 版启动后会自动检查 GitHub Releases 新版本；
- 发现新版本会弹窗问你，确认后自动下载、校验 sha256、替换程序并重启；
- 也可以手动到 Releases 页面下载最新 zip。

## 五、服务器模式（不打开界面）

macOS 也可以当服务器跑：

```bash
./DreamBot.app/Contents/MacOS/DreamBot -server \
  -password-file ~/dreambot-password \
  -daily-at 01:00 -idle-lock 0
```

日志直接看终端；关掉终端进程就停了，长期运行建议用 `launchd`（教程-服务器.md 有 systemd 版本，launchd 同理）。
