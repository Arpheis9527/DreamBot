# DreamBot

DramaChain「影帝评选」多号助手（Windows）。基于 FunBot 的 EIP-7702 代打框架改造，只面向 **Polygon 主网** 的影帝评选合约。

- 一个主号通过 EIP-7702 管理一组子号（每 24 个号一组，正好填满一桌）。
- 保留：命令行导入主号 / 子号、从助记词派生钱包、账号组（文件夹）隔离、本地加密。
- 一键流程：部署合约 → 委托 → 入册 → 绑定星探 + 授权 → 批量入场 → 领取归集。
- 目标链没有盟主令/福泽/gas 币功能，界面已隐藏相关入口。

## 目标合约（Polygon 137）

| 项 | 地址 |
|---|---|
| 影帝评选 Arena | `0xC735a00d4EcE5198852680B25454A65B544d7015` |
| DLGNS 代币 | `0xb9Bd3711CE82CD8f04fA4277d41b544db29294F0` |
| 星探关系 | 直接读 Arena 的 `bind/masterOf`（Lineage 就是 Arena） |
| 系统根星探 GENESIS | `0x6C706641F90c543EeC38bD5a1A9978c841518d5e` |

## 第一次使用（Windows）

1. 下载解压到任意普通文件夹（不要放中文路径或网盘同步目录）。
2. 双击 `DreamBot.exe` 打开页面。
3. 导入主号：在文件夹地址栏输入 `powershell` 回车，执行：
   ```powershell
   .\DreamBot.exe -add master
   ```
   设置密钥文件密码（至少 8 位，务必记牢），输入助记词或私钥，核对地址。
4. 同一助记词的子号：在页面「设置 → 从已保存的助记词派生钱包」派生。
   其它助记词/私钥的子号：
   ```powershell
   .\DreamBot.exe -add member
   ```
5. 页面解锁 → 点「一键开始」（会自动部署合约、委托、入册、绑定星探、授权、开打）。
6. 打完点「领取收益并归集」，把收益收回主号。

详见 [docs/教程-Windows.md](docs/教程-Windows.md) 和 [docs/使用说明.txt](docs/使用说明.txt)。

## 从源码编译（可选）

需要 Go 1.26+：

```powershell
cd src
go build -trimpath -ldflags "-s -w -H windowsgui" -o DreamBot.exe .
```

合约字节码由 `src/squad_gen.go` 内嵌，重新生成：

```powershell
python src/tools/gen_squad.py
```

需要 `solc 0.8.28`（路径在脚本开头配置）。

## 目录

- `src/`：Go 源码（主程序、页面、合约源文件）
- `src/contracts/Squad.sol`：7702 委托目标合约
- `src/tools/gen_squad.py`：编译合约并生成 `squad_gen.go`
- `docs/`：使用说明、教程、参考

## 免责声明与来源

- 本工具仅用于技术研究与自用；多号参与、代打可能违反游戏/平台规则，参与前请自行判断。
- 影帝评选是链上抽奖型游戏，代币价格波动极大，**只用亏得起的钱**。
- 本项目基于 [fun-tool/funbot](https://github.com/fun-tool/funbot) 的 MIT 许可代码改造，保留原 LICENSE；与原项目作者/运营方无关联。
