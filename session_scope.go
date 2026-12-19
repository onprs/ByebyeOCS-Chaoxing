package chaoxing

import (
	"context"
	"sync"

	"github.com/onprs/ByebyeOCS-Chaoxing/protocol"
)

// SessionScope 在单次多步操作（如课程同步、取题至提交）内显式保持独立 Cookie 容器与轮换连续性。
// 不依赖 context.Value 隐式传参，调用方随时可通过 Session() 导出最新会话。
type SessionScope struct {
	client     *Client
	jar        *recordingJar
	userAgent  string
	authorized bool
	mu         sync.RWMutex
	closed     bool
}

// NewSessionScope 为给定会话建立显式隔离作用域；不同账号或并发任务应各自创建独立作用域。
func (c *Client) NewSessionScope(session protocol.Session) (*SessionScope, error) {
	if err := protocol.ValidateSession(session); err != nil {
		return nil, err
	}
	jar, err := newRecordingJarFromSession(session)
	if err != nil {
		return nil, err
	}
	return &SessionScope{
		client:     c,
		jar:        jar,
		userAgent:  session.UserAgent,
		authorized: session.Authorized,
	}, nil
}

// Session 导出作用域内包含全部已轮换 Cookie 的最新平台会话。
func (s *SessionScope) Session() protocol.Session {
	if s == nil || s.jar == nil {
		return protocol.Session{}
	}
	return s.jar.exportSession(s.userAgent, s.authorized)
}

// Close 标记作用域结束。
func (s *SessionScope) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
}

func (s *SessionScope) ensureOpen() error {
	if s == nil || s.client == nil || s.jar == nil {
		return protocol.Fail(protocol.FailureIdentityInvalid, protocol.CodeSessionInvalid, "会话作用域未初始化")
	}
	s.mu.RLock()
	closed := s.closed
	s.mu.RUnlock()
	if closed {
		return protocol.Fail(protocol.FailureIdentityInvalid, protocol.CodeSessionInvalid, "会话作用域已关闭")
	}
	return nil
}

// ProbeSubject 在当前作用域内执行可信主体探针核验并保留 Cookie 轮换。
func (s *SessionScope) ProbeSubject(ctx context.Context, req SubjectProbeRequest) (protocol.SubjectProbeResult, error) {
	if err := s.ensureOpen(); err != nil {
		return protocol.SubjectProbeResult{}, err
	}
	return s.client.probeSubjectWithScope(ctx, s, req)
}

// ListCourses 在当前作用域内读取课程列表。
func (s *SessionScope) ListCourses(ctx context.Context) (protocol.CourseListResult, error) {
	if err := s.ensureOpen(); err != nil {
		return protocol.CourseListResult{}, err
	}
	return s.client.listCoursesWithScope(ctx, s)
}

// DiscoverCourse 在当前作用域内完整发现课程目录与任务点。
func (s *SessionScope) DiscoverCourse(ctx context.Context, course protocol.CourseRef) (protocol.CourseSnapshot, error) {
	if err := s.ensureOpen(); err != nil {
		return protocol.CourseSnapshot{}, err
	}
	return s.client.discoverCourseWithScope(ctx, s, course, nil, false)
}

// DiscoverCourseWithHint 在当前作用域内结合结构指纹增量发现课程目录与任务点。
func (s *SessionScope) DiscoverCourseWithHint(ctx context.Context, course protocol.CourseRef, hint protocol.CourseStructureHint) (protocol.CourseSnapshot, error) {
	if err := s.ensureOpen(); err != nil {
		return protocol.CourseSnapshot{}, err
	}
	return s.client.discoverCourseWithHintScope(ctx, s, course, hint)
}

// CheckTask 在当前作用域内执行平台只读任务完成核验。
func (s *SessionScope) CheckTask(ctx context.Context, ref protocol.TaskRef) (protocol.TaskCheckResult, error) {
	if err := s.ensureOpen(); err != nil {
		return protocol.TaskCheckResult{}, err
	}
	return s.client.checkTaskWithScope(ctx, s, ref)
}

// ReadWork 在当前作用域内读取测验试卷，轮换后的 Cookie 自动保留供后续提交复用。
func (s *SessionScope) ReadWork(ctx context.Context, req WorkReadRequest) (protocol.WorkReadResult, error) {
	if err := s.ensureOpen(); err != nil {
		return protocol.WorkReadResult{}, err
	}
	return s.client.readWorkWithScope(ctx, s, req)
}

// PrepareWorkSubmission 在当前作用域内重读试卷、核对指纹并生成可序列化的提交计划。
func (s *SessionScope) PrepareWorkSubmission(ctx context.Context, req WorkPrepareSubmitRequest) (protocol.WorkSubmissionPlan, error) {
	if err := s.ensureOpen(); err != nil {
		return protocol.WorkSubmissionPlan{}, err
	}
	return s.client.prepareWorkSubmissionWithScope(ctx, s, req)
}

// CommitWorkSubmission 在当前作用域内发送已就绪的测验提交计划。
func (s *SessionScope) CommitWorkSubmission(ctx context.Context, req WorkCommitSubmitRequest) (protocol.WorkSubmitResult, error) {
	if err := s.ensureOpen(); err != nil {
		return protocol.WorkSubmitResult{}, err
	}
	return s.client.commitWorkSubmissionWithScope(ctx, s, req)
}

// SubmitWork 在当前作用域内执行重读核对并提交测验答案。
func (s *SessionScope) SubmitWork(ctx context.Context, req WorkSubmitRequest) (protocol.WorkSubmitResult, error) {
	if err := s.ensureOpen(); err != nil {
		return protocol.WorkSubmitResult{}, err
	}
	return s.client.submitWorkWithScope(ctx, s, req)
}

// PrepareMedia 在当前作用域内准备音视频任务并返回可序列化断点计划。
func (s *SessionScope) PrepareMedia(ctx context.Context, req MediaPrepareRequest) (protocol.MediaPlan, error) {
	if err := s.ensureOpen(); err != nil {
		return protocol.MediaPlan{}, err
	}
	return s.client.prepareMediaWithScope(ctx, s, req)
}

// StepMedia 在当前作用域内发送单次音视频进度心跳。
func (s *SessionScope) StepMedia(ctx context.Context, req protocol.MediaStepRequest) (protocol.MediaStepResult, error) {
	if err := s.ensureOpen(); err != nil {
		return protocol.MediaStepResult{}, err
	}
	return s.client.stepMediaWithScope(ctx, s, req)
}

// ExecuteDocument 在当前作用域内执行文档/阅读任务点。
func (s *SessionScope) ExecuteDocument(ctx context.Context, task protocol.TaskRef) (protocol.DocumentExecuteResult, error) {
	if err := s.ensureOpen(); err != nil {
		return protocol.DocumentExecuteResult{}, err
	}
	return s.client.executeDocumentWithScope(ctx, s, task)
}

// RunMedia 在当前作用域内托管执行完整音视频或文档任务。
func (s *SessionScope) RunMedia(ctx context.Context, req MediaRunRequest, onEvent func(context.Context, protocol.MediaEvent) error) (protocol.ExecutionResult, error) {
	if err := s.ensureOpen(); err != nil {
		return protocol.ExecutionResult{}, err
	}
	return s.client.runMediaWithScope(ctx, s, req, onEvent)
}
