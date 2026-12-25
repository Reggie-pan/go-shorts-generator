package worker

import (
	"context"
	"sync"
)

type Queue struct {
	ch          chan string
	cancel      map[string]bool
	cancelFuncs map[string]context.CancelFunc
	mu          sync.Mutex
}

func NewQueue(size int) *Queue {
	return &Queue{
		ch:          make(chan string, size),
		cancel:      map[string]bool{},
		cancelFuncs: map[string]context.CancelFunc{},
	}
}

func (q *Queue) Push(id string) {
	q.ch <- id
}

func (q *Queue) Pop() string {
	return <-q.ch
}

func (q *Queue) PopWithContext(ctx context.Context) (string, error) {
	select {
	case id := <-q.ch:
		return id, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// RegisterCancel 註冊執行中任務的 CancelFunc，以便取消時能立即中斷子程序
func (q *Queue) RegisterCancel(id string, cancelFn context.CancelFunc) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.cancelFuncs == nil {
		q.cancelFuncs = map[string]context.CancelFunc{}
	}
	q.cancelFuncs[id] = cancelFn
	// 若註冊前已被標記取消，立即觸發
	if q.cancel[id] && cancelFn != nil {
		cancelFn()
	}
}

// UnregisterCancel 移除已結束任務的 CancelFunc
func (q *Queue) UnregisterCancel(id string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.cancelFuncs, id)
}

func (q *Queue) Cancel(id string) {
	q.mu.Lock()
	q.cancel[id] = true
	fn := q.cancelFuncs[id]
	q.mu.Unlock()
	if fn != nil {
		fn()
	}
}

func (q *Queue) IsCanceled(id string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.cancel[id]
}

func (q *Queue) RemoveCancel(id string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.cancel, id)
	delete(q.cancelFuncs, id)
}
