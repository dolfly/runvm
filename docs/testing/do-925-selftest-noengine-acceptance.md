# DO-925 验收测试文档：无引擎构建下 iOS 探针 skip(2)

测试方（TO）独立验收文档，与开发方（GO）在 PR #85 中提交的 `cmd/runvm/selftestios_test.go`（手工构造错误串的表驱动单测）互为交叉验证。

## 验收标准 → 测试用例对照

| # | 验收标准 | 用例 | 方式 | 结果 |
|---|---------|------|------|------|
| 1 | 无 libunicorn 构建下 iOS 探针 skip(2)，不提前退出，h5 路径继续 | `TestSelftestIOSNoEngineSkips` + 实机 `runvm selftest` | 单测 + 二进制实测 | 通过 |
| 2 | 有 libunicorn 构建下 open 成功 → 0 | 实机 `runvm selftest`（`-tags unicorn` + `GOLEM_UNICORN` 指向 pip wheel 的 `libunicorn.so.2`） | 二进制实测 | 通过 |
| 3 | 有 libunicorn 构建下其他错误仍 fail(1) | 实机 `runvm selftest`（`-tags unicorn` 但不装 libunicorn → `cannot load libunicorn`） | 二进制实测 | 通过 |
| 4 | no-engine → 2 映射有单测覆盖 | `TestIOSOpenCodeRealNoBackendError`（真实错误）+ GO 侧手工串用例 | 单测 | 通过 |
| 5 | 非哨兵错误不退化为 skip | `TestIOSOpenCodeRealMissingFile`（真实 stat 失败 → 1） | 单测 | 通过 |
| 6 | 无回归 | `go test ./...` 全量、`go vet`、`go build`（双 tag） | 本地全量 | 通过 |

## 测试 Doubles 设计

本验收不使用 mock/stub：缺陷恰恰出在「手工构造的错误串可能与 golem 真实哨兵漂移」，因此测试侧刻意走**真实依赖**：

- `iosprobe.Write()` 写出内嵌 Mach-O arm64 探针；
- `ios.Open()` 真实启动 emulator pool，在 `!unicorn` 构建下必然失败且失败文本即 golem 内部哨兵 `emu: no CPU backend compiled in (build with -tags unicorn)`（golem v0.2.1 `internal/emu/backend.go`，runvm 无法 `errors.Is`，只能按消息匹配）；
- 测试文件带 `//go:build !unicorn` 标签，只在无引擎构建下参与 `go test`，保证确定性。golem 若改写哨兵文本，本测试会先红，挡住静默回归。

## 重跑方法

```bash
# 无引擎构建：skip(2)，继续 h5 路径（容器无 WebKit，h5 open 超时属环境限制）
go build -o /tmp/runvm-plain ./cmd/runvm && /tmp/runvm-plain selftest

# unicorn 构建 + 真实 libunicorn：open 成功 → 0
python3 -m pip install --user unicorn
go build -tags unicorn -o /tmp/runvm-unicorn ./cmd/runvm
GOLEM_UNICORN=$(python3 -c 'import os,unicorn;print(os.path.join(os.path.dirname(unicorn.__file__),"lib","libunicorn.so.2"))') \
  /tmp/runvm-unicorn selftest

# 单测（CI build job 的 go test ./... 即覆盖 !unicorn 用例）
go test ./cmd/... -run 'TestSelftestIOS|TestIOSOpenCode' -v
```

## 实测证据（2027-01-01，TO 容器 linux/amd64，go1.27.3）

修复前（main @ b33efe0，复现缺陷）：

```
✗ ios     open: ios_open: .../probe_darwin_arm64.dylib: emulator: pool warmup 1/1: backend: emu: no CPU backend compiled in (build with -tags unicorn) (run `runvm doctor` if this mentions the engine or libunicorn)
EXIT=1    ← iOS 探针截断，无 h5 输出
```

修复后（PR #85 合入 main 的本地 merge 预览）：

```
# build-plain
selftest: skipped, iOS probe needs a CPU engine (libunicorn)
selftest: open page: h5_open: timed out after 30s waiting for .../page.html
EXIT=1    ← 退出发生在 h5 阶段（容器无 WebKit），iOS 探针已正确 skip

# -tags unicorn，未装 libunicorn（其他错误仍 fail(1)）
✗ ios     open: ... backend(unicorn): emu: cannot load libunicorn (tried libunicorn.so.2, ...): No such file or directory
EXIT=1

# -tags unicorn + GOLEM_UNICORN 指向 libunicorn.so.2（open 成功 → 0）
✓ ios     Mach-O arm64 dylib, add(3,4)=7, engine unicorn, imports 1 ([strlen]), no bionic and no JNI
selftest: open page: h5_open: timed out ...   ← 同样止于 h5 环境限制
```

单测：TO 侧 4 条 + GO 侧 5 条全 PASS；`go test ./...` 全量绿；`gofmt -l` 干净；`go vet`（双 tag）通过；`go build`（双 tag）通过。

## 发现的问题

- 无阻断 / 一般问题。
- 建议级（不阻断）：哨兵按消息文本匹配属不得已（golem 哨兵在 internal 包），若 golem 未来导出可 `errors.Is` 的哨兵值，应改回哨兵比较；`TestIOSOpenCodeRealNoBackendError` 已为此漂移兜底。

## 结论

**通过。** 三条实机路径（无引擎 skip / 有库成功 / 有构建无库 fail）与验收标准逐条对上，修复前缺陷已复现、修复后消失，无回归。
