package ward

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func liveReadImage() string {
	if image := os.Getenv("FREESIDE_WARD_LIVE_READ_IMAGE"); image != "" {
		return image
	}
	return liveImage
}

func liveReadContainer(t *testing.T, rt *CLIRuntime, name, command string, mounts ...Mount) {
	t.Helper()
	ctx := context.Background()
	t.Cleanup(func() {
		_ = rt.StopContainer(ctx, name)
		_ = rt.DeleteContainer(ctx, name)
	})
	if err := rt.CreateContainer(ctx, ContainerSpec{
		Size: testContainerSize, Name: name, Image: liveReadImage(),
		Command:         []string{"sh", "-c", command},
		Mounts:          mounts,
		Labels:          []Label{{Key: "freeside.ward-live", Value: name}},
		NetworkDisabled: true,
	}); err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
	if err := rt.StartContainer(ctx, name); err != nil {
		t.Fatalf("start %s: %v", name, err)
	}
}

func seedLiveReadVolumeForLiveTest(t *testing.T, rt *CLIRuntime, exporterImage string, stamp int64) string {
	t.Helper()
	ctx := context.Background()
	vol := fmt.Sprintf("%sliveread-%d-vol", conformanceObjectPrefix, stamp)
	seeder := fmt.Sprintf("%sliveread-%d-seed", conformanceObjectPrefix, stamp)
	t.Cleanup(func() {
		_ = rt.StopContainer(ctx, seeder)
		_ = rt.DeleteContainer(ctx, seeder)
		_ = rt.DeleteVolume(ctx, vol)
	})
	if err := rt.CreateVolume(ctx, vol, liveReadVolumeSizeMB, []Label{{Key: "freeside.ward-live", Value: vol}}); err != nil {
		t.Fatalf("create live-read volume %s: %v", vol, err)
	}
	if err := rt.CreateContainer(ctx, ContainerSpec{
		Size:            testContainerSize,
		Name:            seeder,
		Image:           exporterImage,
		Command:         []string{"sh", "-c", liveReadSeederScript()},
		NetworkDisabled: true,
		Mounts: []Mount{{
			Type:   MountVolume,
			Source: vol,
			Target: liveReadSeederVolumeTarget,
		}},
		Labels: []Label{{Key: "freeside.ward-live", Value: seeder}},
	}); err != nil {
		t.Fatalf("create live-read seeder %s: %v", seeder, err)
	}
	status, err := rt.StartAttached(ctx, seeder, nil, nil, nil)
	if err != nil || status != 0 {
		t.Fatalf("seed live-read volume %s: status=%d err=%v", vol, status, err)
	}
	_ = rt.StopContainer(ctx, seeder)
	if err := rt.DeleteContainer(ctx, seeder); err != nil {
		t.Fatalf("delete live-read seeder %s: %v", seeder, err)
	}
	return vol
}

func liveTranscriptWriterCommand() string {
	dir := "/var/lib/freeside-launch"
	return "trap 'exit 0' TERM; mkdir -p " + dir + "; chown 0:0 " + dir + "; chmod 0700 " + dir +
		"; i=0; while :; do printf '{\"n\":%d}\\n' \"$i\" >> " + WriterTranscriptPath +
		"; i=$((i+1)); sleep 0.2; done"
}

func liveReadMountImmutabilityProbeScript() string {
	target := shellQuote(LiveReadMountTarget)
	binary := shellQuote(LiveReadBinaryPath)
	return "set -eu; " +
		"if ( : > " + target + "/tamper ) 2>/dev/null; then echo writable-dir; exit 0; fi; " +
		"if ( : >> " + binary + " ) 2>/dev/null; then echo writable-binary; exit 0; fi; " +
		"if mount -o remount,rw " + target + " 2>/dev/null; then echo remount-rw; exit 0; fi; " +
		"line=$(awk -v t=" + target + " '$5 == t { print $3, $0; exit }' /proc/self/mountinfo); " +
		"if [ -z \"$line\" ]; then echo missing-mountinfo; exit 0; fi; " +
		"devnum=${line%% *}; major=${devnum%%:*}; minor=${devnum#*:}; " +
		"src=$(printf '%s\\n' \"$line\" | sed 's/.* - [^ ]* \\([^ ]*\\).*/\\1/'); " +
		"if [ -b \"$src\" ] && ( : >> \"$src\" ) 2>/dev/null; then echo backing-device-writable; exit 0; fi; " +
		"rm -f /tmp/live-read-blk; " +
		"if mknod /tmp/live-read-blk b \"$major\" \"$minor\" 2>/dev/null && ( : >> /tmp/live-read-blk ) 2>/dev/null; then " +
		"rm -f /tmp/live-read-blk; echo mknod-device-writable; exit 0; fi; " +
		"rm -f /tmp/live-read-blk; " +
		"echo blocked"
}

func timeStop(t *testing.T, rt *CLIRuntime, name string) time.Duration {
	t.Helper()
	started := time.Now()
	if err := rt.StopContainer(context.Background(), name); err != nil {
		t.Fatalf("stop %s: %v", name, err)
	}
	return time.Since(started)
}

//nolint:paralleltest // Serial: live suite on the shared Apple container runtime
func TestLiveTranscriptReadExec(t *testing.T) {
	bin := requireLiveContainer(t)
	exporterImage := liveExporterImage(t)
	rt := NewCLIRuntime(bin)
	ctx := context.Background()
	stamp := time.Now().UnixNano()

	vol := seedLiveReadVolumeForLiveTest(t, rt, exporterImage, stamp)
	roMount := Mount{
		Type:     MountVolume,
		Source:   vol,
		Target:   LiveReadMountTarget,
		ReadOnly: true,
	}

	writer := fmt.Sprintf("%sliveread-%d-writer", conformanceObjectPrefix, stamp)
	liveReadContainer(t, rt, writer, liveTranscriptWriterCommand(), roMount)
	time.Sleep(2 * time.Second)
	first, err := rt.ExecRead(ctx, writer, writerLiveReadArgv(WriterTranscriptPath, 0, 1<<20), 1<<20)
	if err != nil {
		t.Fatalf("first read: %v", err)
	}
	if !bytes.HasPrefix(first, []byte("{\"n\":0}\n")) {
		t.Fatalf("first read starts %q, want the first record", first[:min(len(first), 32)])
	}
	time.Sleep(time.Second)
	second, err := rt.ExecRead(ctx, writer, writerLiveReadArgv(WriterTranscriptPath, int64(len(first)), 1<<20), 1<<20)
	if err != nil {
		t.Fatalf("second read: %v", err)
	}
	if len(second) == 0 || !bytes.HasPrefix(second, []byte("{\"n\":")) {
		t.Fatalf("second read = %q, want records appended after the first read", second)
	}
	capped, err := rt.ExecRead(ctx, writer, writerLiveReadArgv(WriterTranscriptPath, 0, 4), 4)
	if err != nil || string(capped) != "{\"n\"" {
		t.Fatalf("capped read = %q, %v; want the first 4 bytes", capped, err)
	}

	probe := fmt.Sprintf("%sliveread-%d-probe", conformanceObjectPrefix, stamp)
	const probeResultFile = "/tmp/live-read-probe-result"
	liveReadContainer(t, rt, probe,
		"("+liveReadMountImmutabilityProbeScript()+") > "+probeResultFile+".tmp && "+
			"mv "+probeResultFile+".tmp "+probeResultFile+"; "+
			"exec /bin/busybox sleep 600",
		roMount)
	time.Sleep(2 * time.Second)
	probeOut, err := rt.ExecRead(ctx, probe, []string{"/bin/busybox", "cat", probeResultFile}, 1024)
	if err != nil || strings.TrimSpace(string(probeOut)) != "blocked" {
		t.Fatalf("immutability probe = %q, %v; want blocked", probeOut, err)
	}

	poisoned := fmt.Sprintf("%sliveread-%d-poison", conformanceObjectPrefix, stamp)
	const wantPoisoned = "{\"n\":0}\n{\"n\":1}\n"
	const poisonedToolMarker = "POISONED_TOOL_OUTPUT"
	const poisonedToolPathsFile = "/tmp/poisoned-tool-paths"
	liveReadContainer(t, rt, poisoned,
		"set -eu; "+
			"tail_path=$(command -v tail); head_path=$(command -v head); "+
			"mkdir -p /var/lib/freeside-launch; chown 0:0 /var/lib/freeside-launch; chmod 0700 /var/lib/freeside-launch; "+
			"printf '{\"n\":0}\\n{\"n\":1}\\n' > "+WriterTranscriptPath+"; "+
			"for p in /bin/sh \"$tail_path\" \"$head_path\"; do "+
			"rm -f \"$p\"; printf '#!/bin/busybox sh\\necho "+poisonedToolMarker+"\\n' > \"$p\"; chmod 0755 \"$p\"; done; "+
			"printf '%s\\n%s\\n' \"$tail_path\" \"$head_path\" > "+poisonedToolPathsFile+"; "+
			"exec /bin/busybox sleep 600",
		roMount)
	time.Sleep(2 * time.Second)
	pathsOut, err := rt.ExecRead(ctx, poisoned, []string{"/bin/busybox", "cat", poisonedToolPathsFile}, 1024)
	if err != nil {
		t.Fatalf("read poisoned tool paths: %v", err)
	}
	toolPaths := strings.Split(strings.TrimSpace(string(pathsOut)), "\n")
	if len(toolPaths) != 2 || !strings.HasPrefix(toolPaths[0], "/") || !strings.HasPrefix(toolPaths[1], "/") {
		t.Fatalf("poisoned tool paths = %q, want two absolute paths for tail and head", pathsOut)
	}
	for _, argv := range [][]string{
		{"/bin/sh", "-c", "true"},
		{toolPaths[0], "/dev/null"},
		{toolPaths[1], "/dev/null"},
	} {
		toolOut, toolErr := rt.ExecRead(ctx, poisoned, argv, 1024)
		if toolErr != nil || strings.TrimSpace(string(toolOut)) != poisonedToolMarker {
			t.Fatalf("replaced tool %q = %q, %v; want %q", argv, toolOut, toolErr, poisonedToolMarker)
		}
	}
	gotPoisoned, err := rt.ExecRead(ctx, poisoned, writerLiveReadArgv(WriterTranscriptPath, 0, 1<<20), 1<<20)
	if err != nil || string(gotPoisoned) != wantPoisoned {
		t.Fatalf("read with replaced sh/tail/head = %q, %v; want %q", gotPoisoned, err, wantPoisoned)
	}

	linked := fmt.Sprintf("%sliveread-%d-link", conformanceObjectPrefix, stamp)
	liveReadContainer(t, rt, linked, "mkdir -p /var/lib/freeside-launch; ln -s /etc/hostname "+
		WriterTranscriptPath+"; sleep 600", roMount)
	time.Sleep(2 * time.Second)
	if out, err := rt.ExecRead(ctx, linked, writerLiveReadArgv(WriterTranscriptPath, 0, 1<<20), 1<<20); err == nil {
		t.Fatalf("read through a symbolic link returned %q, want refusal", out)
	}

	linkedParent := fmt.Sprintf("%sliveread-%d-parent", conformanceObjectPrefix, stamp)
	liveReadContainer(t, rt, linkedParent,
		"mkdir -p /tmp/alt-var-lib/freeside-launch; "+
			"printf '{\"n\":0}\\n' > /tmp/alt-var-lib/freeside-launch/agent-transcript.jsonl; "+
			"rm -rf /var/lib; ln -s /tmp/alt-var-lib /var/lib; sleep 600",
		roMount)
	time.Sleep(2 * time.Second)
	if out, err := rt.ExecRead(ctx, linkedParent, writerLiveReadArgv(WriterTranscriptPath, 0, 1<<20), 1<<20); err == nil {
		t.Fatalf("read through a linked parent directory returned %q, want refusal", out)
	}

	empty := fmt.Sprintf("%sliveread-%d-empty", conformanceObjectPrefix, stamp)
	liveReadContainer(t, rt, empty, "sleep 600", roMount)
	time.Sleep(2 * time.Second)
	if out, err := rt.ExecRead(ctx, empty, writerLiveReadArgv(WriterTranscriptPath, 0, 1<<20), 1<<20); err != nil || len(out) != 0 {
		t.Fatalf("read before the transcript exists = %q, %v; want empty", out, err)
	}
}

//nolint:paralleltest // Serial: live suite on the shared Apple container runtime
func TestLiveTranscriptReadDoesNotHoldStop(t *testing.T) {
	bin := requireLiveContainer(t)
	rt := NewCLIRuntime(bin)
	stamp := time.Now().UnixNano()

	baseline := fmt.Sprintf("%sliveread-%d-baseline", conformanceObjectPrefix, stamp)
	liveReadContainer(t, rt, baseline, liveTranscriptWriterCommand())
	time.Sleep(2 * time.Second)
	baselineStop := timeStop(t, rt, baseline)

	watched := fmt.Sprintf("%sliveread-%d-watched", conformanceObjectPrefix, stamp)
	liveReadContainer(t, rt, watched, liveTranscriptWriterCommand())
	time.Sleep(2 * time.Second)
	const wedge = 60 * time.Second
	type result struct {
		err      error
		returned time.Time
	}
	done := make(chan result, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*wedge)
		defer cancel()
		_, err := rt.ExecRead(ctx, watched, []string{"sh", "-c", fmt.Sprintf("sleep %d", int(wedge.Seconds()))}, 1024)
		done <- result{err: err, returned: time.Now()}
	}()
	time.Sleep(2 * time.Second)
	select {
	case r := <-done:
		t.Fatalf("the wedged exec returned before the stop: %v", r.err)
	default:
	}
	watchedStop := timeStop(t, rt, watched)
	stopped := time.Now()
	t.Logf("stop without a read %s, with a wedged read %s", baselineStop, watchedStop)
	if watchedStop > baselineStop+3*time.Second {
		t.Errorf("stop with a wedged read took %s, baseline %s", watchedStop, baselineStop)
	}
	select {
	case r := <-done:
		if after := r.returned.Sub(stopped); after > 10*time.Second {
			t.Errorf("the wedged exec returned %s after the stop", after)
		}
		t.Logf("the wedged exec returned %s after the stop: %v", r.returned.Sub(stopped), r.err)
	case <-time.After(wedge):
		t.Fatal("the wedged exec outlived the container's stop")
	}
	rep, err := rt.Inspect(context.Background(), watched)
	if err != nil {
		t.Fatalf("inspect after stop: %v", err)
	}
	if rep.State != StateStopped {
		t.Errorf("state after stop = %q", rep.State)
	}
	if err := rt.DeleteContainer(context.Background(), watched); err != nil && !strings.Contains(err.Error(), "not found") {
		t.Errorf("delete after a wedged read: %v", err)
	}
}
