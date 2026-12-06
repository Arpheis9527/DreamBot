# DreamBot 参考（技术）

## 1. 目标网络与合约

- 网络：Polygon 主网，chainId **137**，gas 币 **POL**
- Arena（影帝评选）：`0xC735a00d4EcE5198852680B25454A65B544d7015`
- 代币（DLGNS）：`0xb9Bd3711CE82CD8f04fA4277d41b544db29294F0`
- 星探关系：**直接读 Arena 的 `bind` / `masterOf`**（没有独立 Lineage 合约）
- 系统根星探（GENESIS）：`0x6C706641F90c543EeC38bD5a1A9978c841518d5e`
- DLGNS/DAI 池（QuickSwap）：`0x796903426e3a112BDc2EB3021C41Eba25440dbb7`

## 2. EIP-7702 多号模型

与 FunBot 相同：

1. 每个账号组由主号部署一份 `Squad` 合约（一次）。
2. 主号和全部成员 EOA 签 `SetCodeAuthorization`，把代码委托到这份 `Squad`
   （账户代码变成 `0xef0100 || Squad`）。
3. 主号发一笔普通交易给**自己**（`to = 主号`），在 Squad 代码里循环对每个成员地址
   发内部 `CALL`：`Squad(member).enter()`。此时：
   - 对游戏来说，`msg.sender` 是成员地址（24 个不同地址，满足一桌要求）；
   - gas 全部由主号出，子号不需要 POL；
   - 一笔交易完成整批入场。
4. 收益：`claimRewards` / `claimLineage` / `claimJiazi` 后把 DLGNS 扫回主号。

安全校验：
- 签名前用多个 Polygon RPC 在同一区块高度核对 `Squad` 运行时字节码；
- 本地内嵌 `squadRuntime` + 不可变变量补丁，与链上代码逐字节比较；
- 本地私钥用 scrypt 加密；待确认交易有 journal，异常退出后可恢复。

## 3. 合约（src/contracts/Squad.sol）

主要外部函数：

| 函数 | 权限 | 作用 |
|---|---|---|
| `enter()` | onlyMaster | 成员地址调用 `ARENA.enterArena()` |
| `playOne/playRound/playSome` | onlySelf | 批量入场（契约内循环成员） |
| `prepareAll` | onlySelf | 绑定星探 + 授权 Arena/主号 |
| `fundSome` | onlySelf | 主号给成员发 DLGNS |
| `collect/harvest/harvestSome/harvestAll` | onlyMaster/onlySelf | 领取回款/师承/片酬并扫回主号 |
| `claimJiaziPage(from)` | onlyMaster | 按 `jiaziCount` 分页领取影帝片酬 |
| `sweep/approveArena/bindShifu` | onlyMaster | 扫币/授权/绑定星探 |
| `pulse(address)` | view | 面板数据（钱包、回款、星探收益、座位、当日场次等） |
| `overview/config` | view | 名册统计、合约配置 |

`pulse` 的字段与 FunBot 保持一致，但数据来源改为 DramaChain Arena：

- `wallet` = `TOKEN.balanceOf(who)`
- `settled` = `ARENA.claimable(who)`
- `lineage` = `ARENA.lineagePending(who)`
- `seated` / `matchesToday` = `ARENA.isSeated` / `ARENA.activityOf`
- `jiazi`/`unsettled` 目标链没有对应只读接口，返回 0（片酬领取后可看余额差）
- `gasBalance` 固定 0（子号不需要 gas）

盟主令（Mandate）、福泽、gas 币相关函数保留同名空实现，避免旧界面调用报错；
界面已用 CSS 隐藏对应入口。

## 4. 与 FunBot/Anubis 版本的差异

| 项 | FunBot（Anubis） | DreamBot（Polygon） |
|---|---|---|
| 链 | Anubis 6714 | Polygon 137 |
| 入场/席位/日限 | 100 / 24 / 12 | 同 |
| 结算 | 100.8 | 101 |
| 影帝片酬 | 200 / 60 有效日 | 200 / 100 有效日 |
| 师承合约 | 独立 LineageRegistry | 并入 Arena |
| 盟主令/福泽 | 有 | 无（隐藏） |
| gas 币 | ERC-20 | 原生 POL（子号无需） |
| 只读接口 | `playerSummary`、`jiaziPage` | `claimable`、`activityOf`、`jiaziCount` |

## 5. 重新生成合约内嵌数据

`src/squad_gen.go` 由 `src/tools/gen_squad.py` 生成，依赖 `solc 0.8.28`：

- optimizer：enabled，runs 200
- EVM：cancun
- metadata：bytecodeHash none，appendCBOR false
- 编译后自动解析 `immutableReferences`（ARENA/TOKEN/LINEAGE/GAS_TOKEN/MASTER/SHIFU/IMPL/DELEGATION_CODEHASH），
  生成 `squadABI`、`squadBytecode`、`squadRuntime`、`squadImmutables`。

修改合约后必须重新生成，否则本地可信代码校验会拒绝委托。

## 6. 编译

```powershell
cd src
go build -trimpath -ldflags "-s -w -H windowsgui" -o DreamBot.exe .
```

（`-H windowsgui` 生成无控制台窗口的 Windows GUI 程序；用终端执行 `-add master`
时仍会继承当前终端，可正常输入。）

## 7. 已验证 / 未验证

已验证：

- 源码编译通过；页面、`/api/state`、启动日志正常；
- 在 Polygon fork 上部署 Squad：部署成功、运行时字节码与本地补丁**逐字节一致**；
- `config()` 返回 7 个地址正确；`overview()` 正常返回当前轮次与日 ID。

未验证（需要有资金的主网账号，交付前请用户自行小额实测）：

- 一次交易 24 个号的 7702 批量入场；
- 结算回款 101 与影帝片酬 200 的实际到账；
- 星探/经纪返佣到账与过期规则；
- DLGNS 转账（EOA→EOA）是否收税。

建议第一次只充最小金额，跑 1 轮确认全流程后再放大。

## 8. 安全与风险

- 保管好密钥文件密码和原始钱包备份；程序会签署主网交易。
- 不要在公共电脑/远程桌面上运行。
- 分享日志前遮住带 `?t=` 的登录链接。
- 项目方随时可能调整代币/金库规则；代币价格波动极大，风险自担。
