# 原生库调用

用户在本机加载 AArch64 ELF `.so`（Android 后端）或 Mach-O arm64 dylib（iOS 后端），列导出符号、调用导出函数、用桩替换函数或应答 JNI 回调，拿回真实返回值。

## Sub-features

- `android-open` 加载 `.so`、跑 `init_array`/`JNI_OnLoad`，返回 `android-N`；`pool` 开引擎池。
- `android-symbols` 列导出函数（直接读 ELF，不依赖会话能否启动）。
- `android-hook` 把导出函数换成「返回常量」的桩。
- `android-java-stub` 应答库经 JNI 发起的 Java 回调。
- `android-call` 调导出函数，返回 `value/hex/i32`。
- `ios-open` 加载 Mach-O dylib，返回 `ios-N`（无 JNI、无 bionic）；按魔数分流，`android_open` 遇 Mach-O 自动转 iOS。
- `ios-symbols` / `ios-imports` 列导出/导入符号；`ios-call` 调导出函数。

## How to get to it (user POV)

- MCP `tools/call android_open {so}` → `android_symbols` → `android_call`；iOS 同理 `ios_open {dylib}` → `ios_call`。
- 提示词 `prompts/get inspect-native-lib {so, symbol}` 实例化「加载 .so→列导出→调用→必要时 hook→关闭」。
- `runvm doctor` 会真起一个 bionic emulator 探测 `cpu engine`；`runvm selftest` 用内嵌 arm64 dylib 探针 `add(3,4)` 期望 7。

## Driving it with runvm-mcp

Preconditions:

- 二进制带 unicorn 引擎（`make build`，`-tags unicorn`），且 `libunicorn.so.2` 可达（或 `GOLEM_UNICORN` 指向它）。`runvm-mcp.sh doctor` 的 `cpu engine` 报 `✓`，否则按前置缺失跳过。
- 一份 AArch64 ELF `.so`（仓库 `examples/android/` 或 `scripts/` 的测试样本）。

- **列符号。** 跑 `tools/call android_symbols`，参数 `{"session":"<要定位文件的会话或路径>"}`（读 ELF 不启动 emulator）。列出导出函数名。
- **开会话。** 跑 `tools/call android_open`，参数 `{"so":"<abs路径>"}`。返回 `android-N`。
- **调用。** 跑 `tools/call android_call`，参数 `{"session":"android-N","symbol":"fib","args":[20]}`。返回 `value`/`hex`/`i32`，`fib(20)` 期望 `6765`。
- **出参 buffer。** 对写进 out-param 的函数，`args` 用 `{"buffer":N}` 形态，调用后读回 hex/ascii。
- **hook。** 跑 `tools/call android_hook`，参数 `{"session":"android-N","symbol":"<某函数>","returns":0}`；再 `android_call` 该函数，恒返回 0。
- **关闭。** 跑 `tools/call android_close {"session":"android-N"}`。
- **证明。** 存 `artifacts/native-libs/symbols.json`、`call.json`（`fib(20)=6765`）、`hook.json`；返回值与 ELF 导出一致。

## Gotchas

- `cpu engine` 未编译（`build-plain`）或 libunicorn 缺失时，`android_open` 报「no CPU backend compiled in」——这是构建/环境问题，不是符号问题；`android_symbols` 仍能读 ELF 导出表。
- `android_call` 的 `args` 三种形态：整数、字符串（`char*` 拷进 guest 内存）、`{"buffer":N}`（出参）；负数按补码传，别传错形态。
- `android_open` 按**容器格式**分流：传 Mach-O dylib 会转 iOS 语义并返回 `ios-N`，结果带 `routed_to:"ios"`——别把 dylib 当 ELF 断言。
- iOS 只到「纯计算」：dylib 自己定义的符号能跑，`libSystem`/Objective-C 导入的没有实现（直接调报「imported but has no implementation」，库内部调拿到乐观 0）。dylib 必须非 lazy bind（`-Wl,-bind_at_load` 或 `-Wl,-fixup_chains`）。
- 一个 emulator 不是并发安全的：同一会话调用串行，并发靠 `pool` 多开引擎或开多个会话。
- `runvm selftest` 在无引擎构建上**到 iOS 探针就以退出码 1 终止**（`selftestIOS` 对 `ios_open` 失败返回 1，不是 2=skip），所以 `build-plain` 下永远跑不到后面的 h5 两色截图——别把 selftest 退出 1 当成 h5 截图失败。
