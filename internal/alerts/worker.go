package alerts

import (
	"context"
	"sync"
	"time"
)

const (
	defaultReconcileInterval = time.Second
	defaultReconcileBatch    = 200
)

type Worker struct {
	repository *Repository
	sender     MessageSender
	onError    func(error)
	interval   time.Duration

	mu      sync.Mutex
	running bool
	cancel  context.CancelFunc
	done    chan struct{}
}

func NewWorker(repository *Repository, sender MessageSender, onError func(error)) (*Worker, error) {
	if repository == nil || sender == nil {
		return nil, ErrInvalidInput
	}
	return &Worker{repository: repository, sender: sender, onError: onError, interval: defaultReconcileInterval}, nil
}

func (worker *Worker) Start(parent context.Context) error {
	if worker == nil || parent == nil {
		return ErrInvalidInput
	}
	worker.mu.Lock()
	defer worker.mu.Unlock()
	if worker.running || parent.Err() != nil {
		return ErrInvalidInput
	}
	ctx, cancel := context.WithCancel(parent)
	worker.cancel = cancel
	worker.done = make(chan struct{})
	worker.running = true
	go worker.run(ctx, worker.done)
	return nil
}

func (worker *Worker) run(ctx context.Context, done chan struct{}) {
	defer func() {
		worker.mu.Lock()
		worker.running = false
		worker.cancel = nil
		worker.mu.Unlock()
		close(done)
	}()
	// Keep the initial reconciliation ahead of the first delivery, then
	// let subsequent reconciliations proceed while SMTP is blocked.
	worker.reconcile(ctx)
	var delivery sync.WaitGroup
	delivery.Go(func() {
		worker.dispatch(ctx)
		worker.periodic(ctx, worker.dispatch)
	})
	worker.periodic(ctx, worker.reconcile)
	delivery.Wait()
}

func (worker *Worker) periodic(ctx context.Context, work func(context.Context)) {
	ticker := time.NewTicker(worker.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			work(ctx)
		}
	}
}

func (worker *Worker) dispatch(ctx context.Context) {
	for range 20 {
		processed, err := worker.repository.DispatchOne(ctx, worker.sender)
		if err != nil {
			if ctx.Err() == nil && worker.onError != nil {
				worker.onError(err)
			}
			return
		}
		if !processed {
			return
		}
	}
}

func (worker *Worker) reconcile(ctx context.Context) {
	for range 10 {
		processed, err := worker.repository.ReconcileHealthEvents(ctx, defaultReconcileBatch)
		if err != nil {
			if ctx.Err() == nil && worker.onError != nil {
				worker.onError(err)
			}
			return
		}
		if processed < defaultReconcileBatch {
			return
		}
	}
}

func (worker *Worker) Stop() {
	if worker == nil {
		return
	}
	worker.mu.Lock()
	if !worker.running {
		worker.mu.Unlock()
		return
	}
	cancel, done := worker.cancel, worker.done
	worker.mu.Unlock()
	cancel()
	<-done
}
