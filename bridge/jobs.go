package bridge

import (
	"context"
	"encoding/json"
	"strconv"
	"sync"
	"time"

	chaoxing "github.com/onprs/ByebyeOCS-Chaoxing"
	"github.com/onprs/ByebyeOCS-Chaoxing/protocol"
)

const (
	maxJobBufferedEvents = 512
	maxRetainedJobs      = 64
	maxPollWaitMs        = 30_000
)

// JobEvent 是托管异步任务产出的单条有序事件，支持推（EventSink）与拉（PollEvents）双模式消费。
type JobEvent struct {
	Seq       int64           `json:"seq"`
	JobID     string          `json:"job_id"`
	Method    string          `json:"method"`
	Type      string          `json:"type"`
	Timestamp time.Time       `json:"timestamp"`
	Payload   json.RawMessage `json:"payload,omitempty"`
	Error     *protocol.Error `json:"error,omitempty"`
}

// JobStartResult 是 StartJob 成功后的返回值。
type JobStartResult struct {
	JobID     string    `json:"job_id"`
	Method    string    `json:"method"`
	StartedAt time.Time `json:"started_at"`
}

// JobPollResult 是 PollEvents 的返回值。
// 当慢轮询导致环形缓冲早期事件被淘汰时，Truncated 为 true，OldestSeq 标明当前缓冲中仍保留的最早序号。
type JobPollResult struct {
	JobID     string     `json:"job_id"`
	Method    string     `json:"method"`
	Done      bool       `json:"done"`
	Status    string     `json:"status"`
	OldestSeq int64      `json:"oldest_seq"`
	LastSeq   int64      `json:"last_seq"`
	Truncated bool       `json:"truncated"`
	Events    []JobEvent `json:"events"`
}

type managedJob struct {
	id     string
	method string
	cancel context.CancelFunc

	mu      sync.Mutex
	events  []JobEvent
	lastSeq int64
	done    bool
	status  string
	notify  chan struct{}
}

func newManagedJob(id, method string, cancel context.CancelFunc) *managedJob {
	return &managedJob{
		id:     id,
		method: method,
		cancel: cancel,
		status: "running",
		notify: make(chan struct{}),
	}
}

func (j *managedJob) emit(eventType string, payload any, protoErr *protocol.Error, sink EventSink) JobEvent {
	var raw json.RawMessage
	if payload != nil {
		raw, _ = json.Marshal(payload)
	}
	j.mu.Lock()
	j.lastSeq++
	ev := JobEvent{
		Seq:       j.lastSeq,
		JobID:     j.id,
		Method:    j.method,
		Type:      eventType,
		Timestamp: time.Now().UTC(),
		Payload:   raw,
		Error:     protoErr,
	}
	j.events = append(j.events, ev)
	if len(j.events) > maxJobBufferedEvents {
		j.events = j.events[len(j.events)-maxJobBufferedEvents:]
	}
	if eventType == "completed" || eventType == "failed" || eventType == "cancelled" {
		j.done = true
		j.status = eventType
	}
	close(j.notify)
	j.notify = make(chan struct{})
	j.mu.Unlock()

	if sink != nil {
		pushEventToSink(ev, sink)
	}
	return ev
}

func pushEventToSink(ev JobEvent, sink EventSink) {
	if sink == nil {
		return
	}
	if encoded, err := json.Marshal(ev); err == nil {
		sink.OnEvent(encoded)
	}
}

func (j *managedJob) poll(ctx context.Context, afterSeq int64, waitMs int64) JobPollResult {
	if waitMs < 0 {
		waitMs = 0
	}
	if waitMs > maxPollWaitMs {
		waitMs = maxPollWaitMs
	}
	deadline := time.Now().Add(time.Duration(waitMs) * time.Millisecond)
	for {
		j.mu.Lock()
		var collected []JobEvent
		for _, ev := range j.events {
			if ev.Seq > afterSeq {
				collected = append(collected, ev)
			}
		}
		done := j.done
		status := j.status
		lastSeq := j.lastSeq
		oldestSeq := int64(0)
		if len(j.events) > 0 {
			oldestSeq = j.events[0].Seq
		}
		truncated := oldestSeq > 1 && oldestSeq > afterSeq+1
		ch := j.notify
		j.mu.Unlock()

		if len(collected) > 0 || done || waitMs == 0 || ctx.Err() != nil {
			if collected == nil {
				collected = []JobEvent{}
			}
			return JobPollResult{
				JobID:     j.id,
				Method:    j.method,
				Done:      done,
				Status:    status,
				OldestSeq: oldestSeq,
				LastSeq:   lastSeq,
				Truncated: truncated,
				Events:    collected,
			}
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return JobPollResult{
				JobID:     j.id,
				Method:    j.method,
				Done:      done,
				Status:    status,
				OldestSeq: oldestSeq,
				LastSeq:   lastSeq,
				Truncated: truncated,
				Events:    []JobEvent{},
			}
		}
		timer := time.NewTimer(remaining)
		select {
		case <-ctx.Done():
			timer.Stop()
			waitMs = 0
		case <-ch:
			timer.Stop()
		case <-timer.C:
			waitMs = 0
		}
	}
}

// SupportedJobMethods 返回 StartJob 支持的全部后台托管任务方法名。
func SupportedJobMethods() []string {
	return []string{
		"job.media.run",
		"job.course.discover",
	}
}

type jobMediaRunParams struct {
	Session              chaoxing.Session `json:"session"`
	Task                 chaoxing.TaskRef `json:"task"`
	TaskKind             string           `json:"task_kind,omitempty"`
	MediaDurationSeconds float64          `json:"media_duration_seconds,omitempty"`
}

type jobCourseDiscoverParams struct {
	Session chaoxing.Session              `json:"session"`
	Course  chaoxing.CourseRef            `json:"course"`
	Hint    *chaoxing.CourseStructureHint `json:"hint,omitempty"`
}

// StartJob 启动托管后台异步任务，立即返回 job_id 不阻塞调用线程。
func (e *Engine) StartJob(method string, paramsJSON []byte) []byte {
	e.lifeMu.RLock()
	if e.closed {
		e.lifeMu.RUnlock()
		return MarshalError(protocol.Fail(protocol.FailureStopped, protocol.CodeStopped, "桥接引擎已关闭"))
	}
	e.lifeMu.RUnlock()

	var runner func(ctx context.Context, job *managedJob)
	switch method {
	case "job.media.run":
		var params jobMediaRunParams
		if err := decodeParams(paramsJSON, &params); err != nil {
			return MarshalError(err)
		}
		runner = func(ctx context.Context, job *managedJob) {
			res, err := e.client.RunMedia(ctx, params.Session, chaoxing.MediaRunRequest{
				Task:                 params.Task,
				TaskKind:             params.TaskKind,
				MediaDurationSeconds: params.MediaDurationSeconds,
			}, func(_ context.Context, ev chaoxing.MediaEvent) error {
				job.emit("observation", ev, nil, e.eventSink())
				return nil
			})
			if err != nil {
				norm := normalizeError(err)
				if ctx.Err() != nil || norm.Class == protocol.FailureStopped || norm.Class == protocol.FailureCancelled {
					job.emit("cancelled", res, norm, e.eventSink())
					return
				}
				job.emit("failed", res, norm, e.eventSink())
				return
			}
			job.emit("completed", res, nil, e.eventSink())
		}
	case "job.course.discover":
		var params jobCourseDiscoverParams
		if err := decodeParams(paramsJSON, &params); err != nil {
			return MarshalError(err)
		}
		runner = func(ctx context.Context, job *managedJob) {
			var snap chaoxing.CourseSnapshot
			var err error
			if params.Hint != nil {
				snap, err = e.client.DiscoverCourseWithHint(ctx, params.Session, params.Course, *params.Hint)
			} else {
				snap, err = e.client.DiscoverCourse(ctx, params.Session, params.Course)
			}
			if err != nil {
				norm := normalizeError(err)
				if ctx.Err() != nil {
					job.emit("cancelled", nil, norm, e.eventSink())
					return
				}
				job.emit("failed", nil, norm, e.eventSink())
				return
			}
			job.emit("completed", snap, nil, e.eventSink())
		}
	default:
		return MarshalError(protocol.Fail(protocol.FailurePermanent, protocol.CodeBridgeUnknownMethod, "未知的后台任务方法: "+method))
	}

	e.lifeMu.RLock()
	if e.closed {
		e.lifeMu.RUnlock()
		return MarshalError(protocol.Fail(protocol.FailureStopped, protocol.CodeStopped, "桥接引擎已关闭"))
	}
	jobID := "job-" + strconv.FormatUint(e.seqGen.Add(1), 10)
	ctx, cancel := context.WithCancel(e.baseCtx)
	job := newManagedJob(jobID, method, cancel)

	e.jobsMu.Lock()
	e.jobs[jobID] = job
	e.jobOrder = append(e.jobOrder, jobID)
	e.pruneCompletedJobsLocked()
	e.jobsMu.Unlock()

	startedAt := time.Now().UTC()
	startedEv := job.emit("started", JobStartResult{JobID: jobID, Method: method, StartedAt: startedAt}, nil, nil)

	e.wg.Add(1)
	e.lifeMu.RUnlock()

	go func() {
		defer e.wg.Done()
		defer cancel()
		pushEventToSink(startedEv, e.eventSink())
		runner(ctx, job)
	}()

	return MarshalOK(JobStartResult{
		JobID:     jobID,
		Method:    method,
		StartedAt: startedAt,
	})
}

// PollEvents 按事件序号拉取后台任务的增量事件，可选长轮询 waitMs 毫秒（最大 30000ms）。
func (e *Engine) PollEvents(jobID string, afterSeq int64, waitMs int64) []byte {
	return e.PollEventsContext(context.Background(), jobID, afterSeq, waitMs)
}

// PollEventsContext 与 PollEvents 相同，支持随 ctx 取消或引擎关闭立即唤醒退出（适合 SSE 连接断开）。
func (e *Engine) PollEventsContext(ctx context.Context, jobID string, afterSeq int64, waitMs int64) []byte {
	if ctx == nil {
		ctx = context.Background()
	}
	e.jobsMu.Lock()
	job, ok := e.jobs[jobID]
	e.jobsMu.Unlock()
	if !ok {
		return MarshalError(protocol.Fail(protocol.FailureInvalidTask, protocol.CodeBridgeHandleNotFound, "未找到对应的后台任务: "+jobID))
	}
	pollCtx, pollCancel := context.WithCancel(ctx)
	stopBase := context.AfterFunc(e.baseCtx, pollCancel)
	defer func() {
		stopBase()
		pollCancel()
	}()
	return MarshalOK(job.poll(pollCtx, afterSeq, waitMs))
}

func (e *Engine) pruneCompletedJobsLocked() {
	if len(e.jobOrder) <= maxRetainedJobs {
		return
	}
	kept := make([]string, 0, len(e.jobOrder))
	excess := len(e.jobOrder) - maxRetainedJobs
	for _, id := range e.jobOrder {
		job := e.jobs[id]
		if excess > 0 && job != nil {
			job.mu.Lock()
			done := job.done
			job.mu.Unlock()
			if done {
				delete(e.jobs, id)
				excess--
				continue
			}
		}
		kept = append(kept, id)
	}
	e.jobOrder = kept
}
