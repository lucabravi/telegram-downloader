package bot

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"
)

// FloodWait è l'attesa imposta da Telegram.
type FloodWait struct{ Wait time.Duration }

func (f FloodWait) Error() string { return fmt.Sprintf("Telegram chiede di aspettare %s", f.Wait) }

const (
	sendInterval = 350 * time.Millisecond // al massimo tre messaggi al secondo
	sendAttempts = 3
)

// outbox invia i messaggi uno alla volta, rispettando i limiti di Telegram. Un messaggio non
// riuscito viene ritentato: i lavori devono poter essere ripetuti.
type outbox struct {
	mu   sync.Mutex
	jobs []outgoing
	wake chan struct{}
	busy bool
}

type outgoing struct {
	key string
	do  func(context.Context) error
}

func newOutbox() *outbox { return &outbox{wake: make(chan struct{}, 1)} }

// add accoda un lavoro. Con una chiave, un lavoro uguale ancora in attesa non viene duplicato.
func (o *outbox) add(key string, do func(context.Context) error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if key != "" {
		for _, job := range o.jobs {
			if job.key == key {
				return
			}
		}
	}
	o.jobs = append(o.jobs, outgoing{key, do})
	select {
	case o.wake <- struct{}{}:
	default:
	}
}

// idle indica che non c'è nulla da inviare.
func (o *outbox) idle() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.jobs) == 0 && !o.busy
}

func (o *outbox) next() (outgoing, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.busy = len(o.jobs) > 0
	if !o.busy {
		return outgoing{}, false
	}
	job := o.jobs[0]
	o.jobs = o.jobs[1:]
	return job, true
}

func (o *outbox) run(ctx context.Context) {
	for {
		job, ok := o.next()
		if !ok {
			select {
			case <-o.wake:
				continue
			case <-ctx.Done():
				return
			}
		}
		for attempt := 1; ; attempt++ {
			err := job.do(ctx)
			if err == nil || ctx.Err() != nil {
				break
			}
			wait := 2 * time.Second
			if flood, ok := errors.AsType[FloodWait](err); ok {
				attempt--
				wait = flood.Wait + time.Second
			} else if attempt == sendAttempts {
				log.Printf("Messaggio non inviato: %v", err)
				break
			}
			sleep(ctx, wait)
		}
		sleep(ctx, sendInterval)
	}
}

func sleep(ctx context.Context, wait time.Duration) {
	select {
	case <-time.After(wait):
	case <-ctx.Done():
	}
}
