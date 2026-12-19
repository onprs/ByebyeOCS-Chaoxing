package bridge

import (
	"context"
	"testing"
	"time"
)

func TestManagedJobBufferTruncationSignaling(t *testing.T) {
	_, cancel := context.WithCancel(context.Background())
	defer cancel()

	job := newManagedJob("job-trunc", "job.media.run", cancel)
	total := maxJobBufferedEvents + 15
	for range total {
		job.emit("observation", map[string]int{"step": 1}, nil, nil)
	}

	// 从 seq=0 拉取时，早期 15 条事件已被环形缓冲裁切，必须报告 Truncated=true 及正确 OldestSeq。
	poll0 := job.poll(context.Background(), 0, 0)
	if !poll0.Truncated || poll0.OldestSeq != 16 || poll0.LastSeq != int64(total) || len(poll0.Events) != maxJobBufferedEvents {
		t.Fatalf("截断信号异常: truncated=%v oldest=%d last=%d len=%d", poll0.Truncated, poll0.OldestSeq, poll0.LastSeq, len(poll0.Events))
	}

	// 从最新保留区起点之后继续拉取时，不再误报截断。
	pollRecent := job.poll(context.Background(), poll0.OldestSeq-1, 0)
	if pollRecent.Truncated {
		t.Fatalf("紧邻 oldest_seq-1 拉取不应误报 truncated: %+v", pollRecent)
	}
}

func TestManagedJobPollContextCancelsPromptly(t *testing.T) {
	_, jobCancel := context.WithCancel(context.Background())
	defer jobCancel()

	job := newManagedJob("job-wait", "job.media.run", jobCancel)
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()

	start := time.Now()
	res := job.poll(ctx, 0, 5000)
	elapsed := time.Since(start)
	if elapsed > time.Second {
		t.Fatalf("PollEventsContext 未随 ctx 及时返回，耗时 %v", elapsed)
	}
	if res.Done || len(res.Events) != 0 {
		t.Fatalf("未完成任务应返回空事件集: %+v", res)
	}
}
