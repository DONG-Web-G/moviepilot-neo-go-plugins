package main

import (
	"context"
	"sync"
	"time"
)

// delayedJob 对应上游 APScheduler 中的一个 date/cron 任务。
type delayedJob struct {
	ID      string
	Name    string
	due     time.Time
	delay   time.Duration
	timer   *time.Timer
	running bool
}

// taskScheduler 是插件进程内的延迟任务调度器，等价替代上游为一次性任务、失败重试与
// 随机错峰创建的 BackgroundScheduler：
//   - 周期任务（签到/PT 人生）由宿主 Cron 触发，触发后在本调度器里按随机错峰延迟执行，
//     等价于上游 CronTrigger(jitter=...)；
//   - 失败重试、立即执行、webhook 配置同步使用 date 触发器，replace_existing 语义由
//     相同 ID 覆盖实现；
//   - 任务只在内存中，插件重载/进程退出即丢失（与上游 APScheduler 内存任务一致）。
type taskScheduler struct {
	mu     sync.Mutex
	jobs   map[string]*delayedJob
	closed bool
	now    func() time.Time
}

func newTaskScheduler(now func() time.Time) *taskScheduler {
	if now == nil {
		now = time.Now
	}
	return &taskScheduler{jobs: make(map[string]*delayedJob), now: now}
}

// scheduleIn 在 delay 之后执行 fn，同 ID 任务会被覆盖（replace_existing）。
func (s *taskScheduler) scheduleIn(id, name string, delay time.Duration, fn func(context.Context)) {
	if s == nil {
		return
	}
	if delay < 0 {
		delay = 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	if old, ok := s.jobs[id]; ok && old.timer != nil {
		old.timer.Stop()
	}
	job := &delayedJob{ID: id, Name: name, due: s.now().Add(delay), delay: delay}
	jobs := s.jobs
	job.timer = time.AfterFunc(delay, func() {
		s.mu.Lock()
		cur, ok := jobs[id]
		if !ok || cur != job || s.closed {
			s.mu.Unlock()
			return
		}
		cur.running = true
		delete(jobs, id)
		s.mu.Unlock()
		defer func() {
			s.mu.Lock()
			cur.running = false
			s.mu.Unlock()
		}()
		fn(context.Background())
	})
	s.jobs[id] = job
}

// cancel 取消指定 ID 的待执行任务；不存在时静默返回。
func (s *taskScheduler) cancel(id string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if job, ok := s.jobs[id]; ok {
		if job.timer != nil {
			job.timer.Stop()
		}
		delete(s.jobs, id)
	}
}

// nextRun 返回指定 ID 任务的计划执行时间；不存在时返回 false（对应 get_job() 判空）。
func (s *taskScheduler) nextRun(id string) (time.Time, bool) {
	if s == nil {
		return time.Time{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	job, ok := s.jobs[id]
	if !ok {
		return time.Time{}, false
	}
	return job.due, true
}

// close 取消全部任务并拒绝后续调度，对应上游 stop_service() 的 remove_all_jobs/shutdown。
func (s *taskScheduler) close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	for id, job := range s.jobs {
		if job.timer != nil {
			job.timer.Stop()
		}
		delete(s.jobs, id)
	}
}

// pending 返回当前待执行任务 ID 列表（测试/诊断用）。
func (s *taskScheduler) pending() []string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.jobs))
	for id := range s.jobs {
		out = append(out, id)
	}
	return out
}
