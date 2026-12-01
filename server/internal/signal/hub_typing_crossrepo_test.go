package signal

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
	"time"
)

// ─── F6（t30）：typing 心跳间隔的跨仓一致性 tripwire ───
//
// 背景：typingBroadcastInterval 与前端 client/web/src/stores/typingStore.test.ts
// 里的 BACKEND_TYPING_HEARTBEAT_MS 是「靠注释对齐」的伪同步——后端把 2s 改成 3s
// 时，前端测试照样绿，所谓「对齐」没有任何约束力（评审 F6）。
//
// 方案：在 server 侧加断言测试做 tripwire。本测试做两件事：
//  1. 硬编码期望值 2s —— 任何人改 typingBroadcastInterval 都会立刻红，
//     失败信息里直接写明「必须同步更新前端 BACKEND_TYPING_HEARTBEAT_MS」。
//  2. 真实读取前端测试文件，解析出 BACKEND_TYPING_HEARTBEAT_MS 的数值，
//     与后端常量比对 —— 即便有人只改了前端常量而没改后端，也能被抓住。
//
// 为什么不用 gen-protocol 生成这个常量（方案 a）：typingBroadcastInterval 属于
// internal/signal（服务端节流参数），不在 internal/protocol（wire 协议事实源）；
// 且 genprotocol.Generate() 只静态解析字符串常量与 struct，不支持 time.Duration。
// 为一个非协议常量引入「搬包 + 扩展生成器 + 重生成 golden + 跨仓同步」四步改动，
// 收益远低于复杂度。tripwire 用约 40 行测试达到同样的防漂移效果。

// wantTypingBroadcastInterval 是 typingBroadcastInterval 的期望值。
//
// 若确需修改后端心跳间隔，请按顺序完成三步，否则本测试会持续失败：
//  1. 改 internal/signal/hub_typing.go 的 typingBroadcastInterval；
//  2. 同步改 client/web/src/stores/typingStore.test.ts 的 BACKEND_TYPING_HEARTBEAT_MS；
//  3. 更新本常量的期望值。
const wantTypingBroadcastInterval = 2 * time.Second

// frontendTypingHeartbeatConst 是前端测试文件里承载后端心跳毫秒数的常量名。
const frontendTypingHeartbeatConst = "BACKEND_TYPING_HEARTBEAT_MS"

// TestTypingBroadcastIntervalMatchesFrontend 断言后端 typing 心跳间隔与前端
// 测试里声明的 BACKEND_TYPING_HEARTBEAT_MS 一致，防止注释级伪同步。
func TestTypingBroadcastIntervalMatchesFrontend(t *testing.T) {
	// 第 1 层：后端常量本身的期望值（改后端即红）。
	if typingBroadcastInterval != wantTypingBroadcastInterval {
		t.Fatalf(
			"typingBroadcastInterval = %v, want %v.\n"+
				"若确需修改后端心跳间隔，必须同步更新：\n"+
				"  1) client/web/src/stores/typingStore.test.ts 的 %s\n"+
				"  2) 本文件的 wantTypingBroadcastInterval 期望值",
			typingBroadcastInterval, wantTypingBroadcastInterval, frontendTypingHeartbeatConst)
	}

	// 第 2 层：真实读取前端常量并比对（防只改一边）。
	path := frontendTypingTestPath(t)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read frontend typing test %s: %v", path, err)
	}
	frontendMS, ok := parseFrontendHeartbeatMS(string(raw))
	if !ok {
		t.Fatalf(
			"cannot find %s = <number> in %s;\n"+
				"该常量是跨仓一致性契约的一部分，不可删除或改写成非字面量形式",
			frontendTypingHeartbeatConst, path)
	}
	backendMS := typingBroadcastInterval.Milliseconds()
	if int64(frontendMS) != backendMS {
		t.Fatalf(
			"cross-repo drift: backend typingBroadcastInterval = %dms but frontend %s = %dms.\n"+
				"请同步两侧数值（backend: internal/signal/hub_typing.go，frontend: client/web/src/stores/typingStore.test.ts）",
			backendMS, frontendTypingHeartbeatConst, frontendMS)
	}
}

// frontendTypingTestPath 定位 client 仓的 typingStore.test.ts。
//
// 本测试运行目录是 server/server/internal/signal，向上四级到仓库根
// （GOSpeak/），再进入 client/web/src/stores/。若 client 子模块未初始化
// （如纯后端 CI），文件不存在时跳过而非失败——跨仓约束只在两仓并存时才有意义。
func frontendTypingTestPath(t *testing.T) string {
	t.Helper()
	path := filepath.Join("..", "..", "..", "..", "client", "web", "src", "stores", "typingStore.test.ts")
	if _, err := os.Stat(path); err != nil {
		t.Skipf("client submodule not available at %s, skip cross-repo typing check: %v", path, err)
	}
	return path
}

// parseFrontendHeartbeatMS 从前端测试源码里解析
// const BACKEND_TYPING_HEARTBEAT_MS = 2000; 的数值部分。
func parseFrontendHeartbeatMS(src string) (int, bool) {
	re := regexp.MustCompile("(?m)^\\s*const\\s+" + regexp.QuoteMeta(frontendTypingHeartbeatConst) + "\\s*=\\s*(\\d+)\\s*;")
	m := re.FindStringSubmatch(src)
	if len(m) != 2 {
		return 0, false
	}
	v, err := strconv.Atoi(m[1])
	if err != nil {
		return 0, false
	}
	return v, true
}
