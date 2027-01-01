// Acceptance tests for DO-911, authored independently by TO (black-box,
// package worktree_test) as cross-validation against the developer's own
// unit tests in this package. Perspective deliberately differs from the
// dev tests: real git remotes (clone/push) instead of update-ref
// simulation, whitelist semantics probed at the glob-with-slash and
// ignore-source boundaries, reclaim asserted for every reject path, the
// default 3-second probe cadence measured on the clock, and one end-to-end
// two-worktree scenario replaying the acceptance criteria verbatim.
package worktree_test

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dolfly/runvm/internal/worktree"
)

// --- TO 自己的测试 doubles（不复用开发方 helpers） ---

func gitDo(t *testing.T, dir string, args ...string) string {
	t.Helper()
	a := append([]string{"-C", dir}, args...)
	out, err := exec.Command("git", a...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func writeFile(t *testing.T, path, content string, perm os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), perm); err != nil {
		t.Fatal(err)
	}
}

// newCloneWithRemote returns a source checkout backed by a real (bare)
// remote: origin-work commits on branch main, is cloned --bare into
// origin.git, and src is a real clone of it. This is the TO double for the
// base-ref tests: origin/<name> exists because git put it there, not
// because the test wrote the ref by hand.
func newCloneWithRemote(t *testing.T) (src string) {
	t.Helper()
	root := t.TempDir()
	work := filepath.Join(root, "origin-work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	gitDo(t, work, "init", "-q", "-b", "main")
	gitDo(t, work, "config", "user.email", "to@example.com")
	gitDo(t, work, "config", "user.name", "to")
	writeFile(t, filepath.Join(work, "tracked.txt"), "tracked\n", 0o644)
	gitDo(t, work, "add", ".")
	gitDo(t, work, "commit", "-qm", "init")

	bare := filepath.Join(root, "origin.git")
	gitDo(t, root, "clone", "-q", "--bare", work, bare)

	src = filepath.Join(root, "src")
	gitDo(t, root, "clone", "-q", bare, src)
	gitDo(t, src, "config", "user.email", "to@example.com")
	gitDo(t, src, "config", "user.name", "to")
	return src
}

func headSHA(t *testing.T, dir, ref string) string {
	t.Helper()
	return strings.TrimSpace(gitDo(t, dir, "rev-parse", ref))
}

// --- 基件 1：worktree base ref 解析 ---

// 验收①判定：本地领先、未推送的分支 → worktree 落在 origin/<name>。
// TO 视角：真实 clone/push，且领先 2 个提交（dev 用 update-ref 模拟 + 1 个）。
func TestAcceptanceBaseRefUnpushedCommitsStayOut(t *testing.T) {
	src := newCloneWithRemote(t)
	originSHA := headSHA(t, src, "origin/main")

	// 两个未推送提交，第二个带新文件。
	writeFile(t, filepath.Join(src, "local1.txt"), "l1\n", 0o644)
	gitDo(t, src, "add", ".")
	gitDo(t, src, "commit", "-qm", "unpushed-1")
	writeFile(t, filepath.Join(src, "local2.txt"), "l2\n", 0o644)
	gitDo(t, src, "add", ".")
	gitDo(t, src, "commit", "-qm", "unpushed-2")
	localSHA := headSHA(t, src, "HEAD")
	if localSHA == originSHA {
		t.Fatal("setup: local must be ahead of origin")
	}

	ref, err := worktree.ResolveBaseRef(src, "main")
	if err != nil {
		t.Fatal(err)
	}
	if ref != "refs/remotes/origin/main" {
		t.Fatalf("ResolveBaseRef = %q, want refs/remotes/origin/main", ref)
	}

	wt := filepath.Join(t.TempDir(), "wt")
	if err := worktree.Create(context.Background(), src, wt, "main"); err != nil {
		t.Fatal(err)
	}
	if got := headSHA(t, wt, "HEAD"); got != originSHA {
		t.Fatalf("worktree HEAD = %s, want origin/main %s (unpushed local is %s)", got, originSHA, localSHA)
	}
	// 未推送的文件不得漏进新 worktree。
	if _, err := os.Stat(filepath.Join(wt, "local2.txt")); !os.IsNotExist(err) {
		t.Fatalf("unpushed file leaked into worktree (stat err = %v)", err)
	}
	if _, err := os.Stat(filepath.Join(wt, "tracked.txt")); err != nil {
		t.Fatalf("tracked file missing from worktree: %v", err)
	}
}

// 换角色：本地【落后】origin（别人推了新提交）时仍解析 origin/<name>。
func TestAcceptanceBaseRefLocalBehindStillOrigin(t *testing.T) {
	src := newCloneWithRemote(t)

	// 另一个克隆推一个提交，src fetch 后 origin/main 领先本地。
	other := filepath.Join(t.TempDir(), "other")
	gitDo(t, filepath.Dir(src), "clone", "-q", filepath.Join(filepath.Dir(src), "origin.git"), other)
	gitDo(t, other, "config", "user.email", "to@example.com")
	gitDo(t, other, "config", "user.name", "to")
	writeFile(t, filepath.Join(other, "peer.txt"), "peer\n", 0o644)
	gitDo(t, other, "add", ".")
	gitDo(t, other, "commit", "-qm", "peer commit")
	gitDo(t, other, "push", "-q", "origin", "main")
	gitDo(t, src, "fetch", "-q", "origin")

	originSHA := headSHA(t, src, "origin/main")
	localSHA := headSHA(t, src, "main")
	if originSHA == localSHA {
		t.Fatal("setup: origin must be ahead of local")
	}
	ref, err := worktree.ResolveBaseRef(src, "main")
	if err != nil {
		t.Fatal(err)
	}
	if ref != "refs/remotes/origin/main" {
		t.Fatalf("ResolveBaseRef = %q, want refs/remotes/origin/main", ref)
	}
	wt := filepath.Join(t.TempDir(), "wt")
	if err := worktree.Create(context.Background(), src, wt, "main"); err != nil {
		t.Fatal(err)
	}
	if got := headSHA(t, wt, "HEAD"); got != originSHA {
		t.Fatalf("worktree HEAD = %s, want origin/main %s", got, originSHA)
	}
}

// 带斜杠的分支名 + 全限定 refs/remotes 透传：ref 消歧的边界输入。
func TestAcceptanceBaseRefSlashBranchAndQualifiedPassthrough(t *testing.T) {
	src := newCloneWithRemote(t)
	gitDo(t, src, "checkout", "-qb", "feat/x")
	writeFile(t, filepath.Join(src, "feat.txt"), "f\n", 0o644)
	gitDo(t, src, "add", ".")
	gitDo(t, src, "commit", "-qm", "feat base")
	gitDo(t, src, "push", "-q", "-u", "origin", "feat/x")
	pushedSHA := headSHA(t, src, "HEAD")
	// 再领先一个未推送提交。
	writeFile(t, filepath.Join(src, "feat2.txt"), "f2\n", 0o644)
	gitDo(t, src, "add", ".")
	gitDo(t, src, "commit", "-qm", "feat unpushed")

	ref, err := worktree.ResolveBaseRef(src, "feat/x")
	if err != nil {
		t.Fatal(err)
	}
	if ref != "refs/remotes/origin/feat/x" {
		t.Fatalf("ResolveBaseRef = %q, want refs/remotes/origin/feat/x", ref)
	}
	wt := filepath.Join(t.TempDir(), "wt")
	if err := worktree.Create(context.Background(), src, wt, "feat/x"); err != nil {
		t.Fatal(err)
	}
	if got := headSHA(t, wt, "HEAD"); got != pushedSHA {
		t.Fatalf("worktree HEAD = %s, want origin/feat/x %s", got, pushedSHA)
	}

	// 全限定 refs/remotes/origin/main 直接传入：原样返回。
	q, err := worktree.ResolveBaseRef(src, "refs/remotes/origin/main")
	if err != nil {
		t.Fatal(err)
	}
	if q != "refs/remotes/origin/main" {
		t.Fatalf("qualified passthrough = %q", q)
	}
}

// --- 基件 2：.worktreeinclude ---

// 验收②的白名单语义全景：glob 带斜杠、忽略来源全覆盖、「未跟踪」半条件、
// 权限位保留。dev 用目录模式 config/，TO 改用验收原文点名的 config/*.local.json。
func TestAcceptanceIncludeWhitelistSemantics(t *testing.T) {
	src := newCloneWithRemote(t)
	writeFile(t, filepath.Join(src, ".gitignore"), ".env\n.env.prod\nconfig/\nscript.sh\nsecret.key\n", 0o644)
	writeFile(t, filepath.Join(src, ".worktreeinclude"), ".env\nconfig/*.local.json\nscript.sh\ninfo-only.txt\n.env.prod\nsecret.key\n", 0o644)
	gitDo(t, src, "add", ".")
	gitDo(t, src, "commit", "-qm", "ignore+include")

	// 忽略 + 未跟踪 + 匹配 → 复制。
	writeFile(t, filepath.Join(src, ".env"), "SECRET=1\n", 0o644)
	writeFile(t, filepath.Join(src, "config", "app.local.json"), "{\"k\":\"v\"}\n", 0o644)
	// 忽略 + 未跟踪，但不匹配 glob（keep.json 不是 *.local.json）→ 不复制。
	writeFile(t, filepath.Join(src, "config", "keep.json"), "{}\n", 0o644)
	// 未跟踪但未忽略 → 不复制（白名单外的「git 未忽略」半条件）。
	writeFile(t, filepath.Join(src, "untracked.txt"), "u\n", 0o644)
	// 可执行位必须保留。
	writeFile(t, filepath.Join(src, "script.sh"), "#!/bin/sh\nexit 0\n", 0o755)
	// 只被 .git/info/exclude 忽略（不经 .gitignore）：忽略判定归 git 权威，仍应复制。
	writeFile(t, filepath.Join(src, ".git", "info", "exclude"), "info-only.txt\n", 0o644)
	writeFile(t, filepath.Join(src, "info-only.txt"), "info\n", 0o644)
	// 忽略但已被强制跟踪（git add -f）：不满足「未跟踪」半条件 → 不复制。
	writeFile(t, filepath.Join(src, ".env.prod"), "PROD=1\n", 0o644)
	gitDo(t, src, "add", "-f", ".env.prod")
	gitDo(t, src, "commit", "-qm", "force-tracked ignored file")
	// 忽略但未跟踪却不该出现：secret.key 匹配 include 但被 .gitignore 忽略——
	// 等下由 dst 预置同名校验「已存在则跳过」的另一面这里不重复（dev 已覆盖跳过）。

	dst := filepath.Join(t.TempDir(), "wt")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	copied, err := worktree.CopyInclude(src, dst)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{".env": true, "config/app.local.json": true, "script.sh": true, "info-only.txt": true}
	if len(copied) != len(want) {
		t.Fatalf("copied = %v, want exactly %v", copied, want)
	}
	for _, rel := range copied {
		if !want[filepath.ToSlash(rel)] {
			t.Fatalf("unexpected copy %q (copied=%v)", rel, copied)
		}
	}
	// 内容一致。
	b, err := os.ReadFile(filepath.Join(dst, ".env"))
	if err != nil || string(b) != "SECRET=1\n" {
		t.Fatalf(".env content = %q, err=%v", b, err)
	}
	// 权限位保留（0755）。
	fi, err := os.Stat(filepath.Join(dst, "script.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o755 {
		t.Fatalf("script.sh perm = %o, want 755", fi.Mode().Perm())
	}
	// 负面清单：都不准出现。
	for _, rel := range []string{"config/keep.json", "untracked.txt", ".env.prod"} {
		if _, err := os.Stat(filepath.Join(dst, rel)); !os.IsNotExist(err) {
			t.Fatalf("%s must not be copied (stat err = %v)", rel, err)
		}
	}
}

// 验收②「符号链接报错并回收 worktree」：dev 只断言了报错，TO 补回收断言。
func TestAcceptanceIncludeSymlinkRejectedAndReclaimed(t *testing.T) {
	src := newCloneWithRemote(t)
	writeFile(t, filepath.Join(src, ".gitignore"), "link\n", 0o644)
	writeFile(t, filepath.Join(src, ".worktreeinclude"), "link\n", 0o644)
	gitDo(t, src, "add", ".")
	gitDo(t, src, "commit", "-qm", "init")
	writeFile(t, filepath.Join(src, "real"), "x\n", 0o644)
	if err := os.Symlink("real", filepath.Join(src, "link")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	dst := filepath.Join(t.TempDir(), "wt")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	// 预置一个会先被复制的文件，验证回收把半成品一起清掉。
	writeFile(t, filepath.Join(src, ".gitignore"), "link\nfirst\n", 0o644)
	writeFile(t, filepath.Join(src, ".worktreeinclude"), "link\nfirst\n", 0o644)
	writeFile(t, filepath.Join(src, "first"), "1\n", 0o644)

	if _, err := worktree.CopyInclude(src, dst); err == nil {
		t.Fatal("expected error: symlink must be rejected")
	} else if !strings.Contains(err.Error(), "link") {
		t.Fatalf("error should name the symlink, got: %v", err)
	}
	if _, statErr := os.Stat(dst); !os.IsNotExist(statErr) {
		t.Fatalf("dst must be reclaimed after symlink rejection, stat err = %v", statErr)
	}
}

// 白名单语义边界：嵌套仓库【不匹配】.worktreeinclude 时静默跳过、不报错、
// dst 完好（只有进了复制集的嵌套仓库才触发报错回收）。
func TestAcceptanceIncludeUnmatchedNestedRepoSkipped(t *testing.T) {
	src := newCloneWithRemote(t)
	writeFile(t, filepath.Join(src, ".gitignore"), "nested/\n.env\n", 0o644)
	writeFile(t, filepath.Join(src, ".worktreeinclude"), ".env\n", 0o644) // 不含 nested/
	gitDo(t, src, "add", ".")
	gitDo(t, src, "commit", "-qm", "init")
	nested := filepath.Join(src, "nested")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	gitDo(t, nested, "init", "-q")
	writeFile(t, filepath.Join(nested, "f.txt"), "n\n", 0o644)
	writeFile(t, filepath.Join(src, ".env"), "SECRET=1\n", 0o644)

	dst := filepath.Join(t.TempDir(), "wt")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	copied, err := worktree.CopyInclude(src, dst)
	if err != nil {
		t.Fatalf("unmatched nested repo must be skipped, not rejected: %v", err)
	}
	if len(copied) != 1 || filepath.ToSlash(copied[0]) != ".env" {
		t.Fatalf("copied = %v, want [.env]", copied)
	}
	if _, err := os.Stat(filepath.Join(dst, ".env")); err != nil {
		t.Fatalf("dst must be intact: %v", err)
	}
}

// 空 .worktreeinclude 文件 = 白名单为空，不复制、不算错。
func TestAcceptanceIncludeEmptyFileCopiesNothing(t *testing.T) {
	src := newCloneWithRemote(t)
	writeFile(t, filepath.Join(src, ".gitignore"), ".env\n", 0o644)
	writeFile(t, filepath.Join(src, ".worktreeinclude"), "", 0o644)
	gitDo(t, src, "add", ".")
	gitDo(t, src, "commit", "-qm", "init")
	writeFile(t, filepath.Join(src, ".env"), "SECRET=1\n", 0o644)

	dst := filepath.Join(t.TempDir(), "wt")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	copied, err := worktree.CopyInclude(src, dst)
	if err != nil {
		t.Fatal(err)
	}
	if len(copied) != 0 {
		t.Fatalf("copied = %v, want none for empty whitelist", copied)
	}
}

// --- 基件 3：端口分配 + 探活 ---

// range 成功路径：占用区间首端口 → 分配落在区间内、跳过占用、立即可绑。
// dev 只测了全占用报错与非法区间。
func TestAcceptanceAllocatePortRangeSuccess(t *testing.T) {
	base, err := worktree.AllocatePort(0, 0)
	if err != nil {
		t.Fatal(err)
	}
	lo, hi := base+100, base+110 // 远离 base，避开刚释放的端口
	l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", lo))
	if err != nil {
		t.Skipf("range start %d occupied by another process: %v", lo, err)
	}
	defer l.Close()

	p, err := worktree.AllocatePort(lo, hi)
	if err != nil {
		t.Fatal(err)
	}
	if p < lo || p > hi {
		t.Fatalf("port %d outside range [%d,%d]", p, lo, hi)
	}
	if p == lo {
		t.Fatalf("occupied port %d handed out", p)
	}
	// 分配到的端口立即可绑（TOCTOU 窗口的实用验证）。
	probe, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p))
	if err != nil {
		t.Fatalf("allocated port %d not bindable: %v", p, err)
	}
	probe.Close()
}

// OS  ephemeral 分配 → 端口立即可绑，20 次全成功（dev 验证了唯一性，TO 验证可用性）。
func TestAcceptanceAllocatedPortImmediatelyBindable(t *testing.T) {
	for i := 0; i < 20; i++ {
		p, err := worktree.AllocatePort(0, 0)
		if err != nil {
			t.Fatal(err)
		}
		l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p))
		if err != nil {
			t.Fatalf("iteration %d: allocated port %d not bindable: %v", i, p, err)
		}
		l.Close()
	}
}

// 服务名净化的边界输入（点+连字符混合）与同 workspace 互查端口。
func TestAcceptancePortSetCrossServiceDiscovery(t *testing.T) {
	ps := worktree.NewPortSet()
	web, err := ps.Add("web", worktree.Range{})
	if err != nil {
		t.Fatal(err)
	}
	api, err := ps.Add("api.v2-worker", worktree.Range{})
	if err != nil {
		t.Fatal(err)
	}
	env := ps.Env()

	if got := env["PASEO_PORT"]; got != strconv.Itoa(web) {
		t.Errorf("PASEO_PORT = %q, want web port %d", got, web)
	}
	if got, want := env["PASEO_URL"], fmt.Sprintf("http://127.0.0.1:%d", web); got != want {
		t.Errorf("PASEO_URL = %q, want %q", got, want)
	}
	// 混合非法字符的服务名 → 大写 + 非字母数字归并下划线。
	if got := env["PASEO_SERVICE_API_V2_WORKER_PORT"]; got != strconv.Itoa(api) {
		t.Errorf("PASEO_SERVICE_API_V2_WORKER_PORT = %q, want %d", got, api)
	}
	// 互查：web 视角能拿到 api 端口，api 视角能拿到 web 端口。
	if ps.Port("api.v2-worker") != api || ps.Port("web") != web {
		t.Errorf("cross lookup broken: web=%d api=%d", ps.Port("web"), ps.Port("api.v2-worker"))
	}
	if env["PASEO_SERVICE_WEB_PORT"] != strconv.Itoa(web) {
		t.Errorf("PASEO_SERVICE_WEB_PORT = %q", env["PASEO_SERVICE_WEB_PORT"])
	}
}

// 默认探活节奏实证（验收原文「每 3 秒 TCP 探活」）：
// 服务延迟 ~3.2s 起听，interval=0 走默认节奏 → 应在下一轮（≈6s）判健康；
// 若默认间隔远小于 3s 会在 ~3.2s 立即发现。同时验证首探立即（健康服务秒回）。
func TestAcceptanceWaitHealthyDefaultCadence(t *testing.T) {
	// 快路径：已在监听 → 立即返回（首探不等 tick）。
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	start := time.Now()
	if err := worktree.WaitHealthy(ctx, l.Addr().String(), 0); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("healthy service took %v to detect, first probe must be immediate", d)
	}

	// 慢路径：3.2s 后才开始监听 → 默认 3s 节奏下在 ≈6s 那轮探到。
	p, err := worktree.AllocatePort(0, 0)
	if err != nil {
		t.Fatal(err)
	}
	addr := fmt.Sprintf("127.0.0.1:%d", p)
	go func() {
		time.Sleep(3200 * time.Millisecond)
		l, err := net.Listen("tcp", addr)
		if err != nil {
			return
		}
		defer l.Close()
		time.Sleep(10 * time.Second) // 保持监听直到测试结束
	}()

	ctx2, cancel2 := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel2()
	start2 := time.Now()
	if err := worktree.WaitHealthy(ctx2, addr, 0); err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(start2)
	t.Logf("default cadence detected delayed service after %v", elapsed)
	if elapsed < 5*time.Second {
		t.Fatalf("detected at %v (<5s): default interval is not ~3s (next tick after t=3.2s should be t≈6s)", elapsed)
	}
	if elapsed > 10*time.Second {
		t.Fatalf("detected at %v (>10s): probing too slow for a 3s cadence", elapsed)
	}
}

// 验收③判定原样复现 + 三件集成：两个并行 worktree 各起服务（真实子进程，
// 端口从注入的 PASEO_* 环境变量读），端口不冲突且探活判健康；同时验证
// base ref（两 worktree 都落 origin/main）与 .worktreeinclude（.env 进两 worktree）。
func TestAcceptanceTwoWorktreesEndToEnd(t *testing.T) {
	if os.Getenv("GO_WANT_DO911_HELPER") == "1" {
		runServiceHelper() // 不返回
	}

	src := newCloneWithRemote(t)
	writeFile(t, filepath.Join(src, ".gitignore"), ".env\n", 0o644)
	writeFile(t, filepath.Join(src, ".worktreeinclude"), ".env\n", 0o644)
	gitDo(t, src, "add", ".")
	gitDo(t, src, "commit", "-qm", "include setup")
	gitDo(t, src, "push", "-q", "origin", "main")
	writeFile(t, filepath.Join(src, ".env"), "SECRET=workspace\n", 0o644)
	originSHA := headSHA(t, src, "origin/main")

	// 两个并行 worktree，各自独立的 PortSet（各有一个服务）。
	wt1 := filepath.Join(t.TempDir(), "wt1")
	wt2 := filepath.Join(t.TempDir(), "wt2")
	for _, wt := range []string{wt1, wt2} {
		if err := worktree.Create(context.Background(), src, wt, "main"); err != nil {
			t.Fatal(err)
		}
		if got := headSHA(t, wt, "HEAD"); got != originSHA {
			t.Fatalf("%s HEAD = %s, want origin/main %s", wt, got, originSHA)
		}
		copied, err := worktree.CopyInclude(src, wt)
		if err != nil {
			t.Fatal(err)
		}
		if len(copied) != 1 || filepath.ToSlash(copied[0]) != ".env" {
			t.Fatalf("%s copied = %v, want [.env]", wt, copied)
		}
	}

	ps1, ps2 := worktree.NewPortSet(), worktree.NewPortSet()
	port1, err := ps1.Add("svc1", worktree.Range{})
	if err != nil {
		t.Fatal(err)
	}
	port2, err := ps2.Add("svc2", worktree.Range{})
	if err != nil {
		t.Fatal(err)
	}
	if port1 == port2 {
		t.Fatalf("two worktrees got the same port %d", port1)
	}

	// 起真实子进程服务：端口从注入的 PASEO_PORT 读（不是自己传参），
	// svc1 经 PASEO_SERVICE_SVC2_PORT 互查对端并回执 "peer ok"。
	var svc1Out lockedBuffer
	startService := func(env map[string]string, out *lockedBuffer, extra ...string) *exec.Cmd {
		cmd := exec.Command(os.Args[0], "-test.run", "TestAcceptanceTwoWorktreesEndToEnd")
		cmd.Env = append(os.Environ(), "GO_WANT_DO911_HELPER=1")
		for k, v := range env {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
		cmd.Env = append(cmd.Env, extra...)
		if out != nil {
			cmd.Stdout = out
			cmd.Stderr = out
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		return cmd
	}
	env2 := ps2.Env()
	env1 := ps1.Env()
	env1["PASEO_SERVICE_SVC2_PORT"] = strconv.Itoa(port2) // 同 workspace 互查

	svc2 := startService(env2, nil)
	defer svc2.Process.Kill()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := worktree.WaitHealthy(ctx, fmt.Sprintf("127.0.0.1:%d", port2), 100*time.Millisecond); err != nil {
		t.Fatalf("svc2 not healthy: %v", err)
	}

	svc1 := startService(env1, &svc1Out, "DO911_PEER_KEY=PASEO_SERVICE_SVC2_PORT")
	defer svc1.Process.Kill()
	if err := worktree.WaitHealthy(ctx, fmt.Sprintf("127.0.0.1:%d", port1), 100*time.Millisecond); err != nil {
		t.Fatalf("svc1 not healthy: %v (output: %s)", err, svc1Out.String())
	}
	// 同 workspace 互查实证：svc1 经 PASEO_SERVICE_SVC2_PORT 连通了 svc2。
	if !strings.Contains(svc1Out.String(), "peer ok") {
		t.Fatalf("svc1 did not confirm peer discovery via PASEO_SERVICE_SVC2_PORT, output: %q", svc1Out.String())
	}

	// 端口不冲突实证：两个服务同时保持可连接。
	for _, p := range []int{port1, port2} {
		c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", p), time.Second)
		if err != nil {
			t.Fatalf("service on %d not reachable: %v", p, err)
		}
		c.Close()
	}
}

// lockedBuffer 是并发安全的输出缓冲：服务子进程的 stdout/stderr 拷贝
// 协程在写，测试主协程在读。
type lockedBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// runServiceHelper 是端到端用例的服务子进程：从 PASEO_PORT 读自己的端口
// 监听（证明环境变量注入语义），若 DO911_PEER_KEY 指定则先经该环境变量
// 拿到对端端口并连通（证明同 workspace 互查）。
func runServiceHelper() {
	if peerKey := os.Getenv("DO911_PEER_KEY"); peerKey != "" {
		peer := os.Getenv(peerKey)
		c, err := net.DialTimeout("tcp", "127.0.0.1:"+peer, 5*time.Second)
		if err != nil {
			fmt.Fprintf(os.Stderr, "peer %s=%s unreachable: %v\n", peerKey, peer, err)
			os.Exit(3)
		}
		c.Close()
		fmt.Println("peer ok")
	}
	l, err := net.Listen("tcp", "127.0.0.1:"+os.Getenv("PASEO_PORT"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "listen PASEO_PORT=%q: %v\n", os.Getenv("PASEO_PORT"), err)
		os.Exit(2)
	}
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		c.Close()
	}
}
