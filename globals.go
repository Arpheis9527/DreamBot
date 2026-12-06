package main

// allowNewShifu 允许连接"星探地址与上次记录不同"的合约，默认关闭以防调包。
// 放在无构建标签的文件里，安卓库构建（androidlib）也会编进来。
var allowNewShifu bool

// testMode 本地 fork 测试模式（-rpc-only）：界面提示不要导入真号。
var testMode bool
