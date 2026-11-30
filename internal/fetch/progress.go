// Package fetch scarica i file: collegamenti diretti e flussi HLS.
package fetch

import "sync/atomic"

// Progress è l'avanzamento di un download, aggiornato mentre si scarica.
type Progress struct {
	received, total, permille atomic.Int64
}

// Reset azzera l'avanzamento, per un tentativo che riparte da capo.
func (p *Progress) Reset() {
	p.received.Store(0)
	p.total.Store(0)
	p.permille.Store(0)
}

// SetTotal imposta la dimensione prevista.
func (p *Progress) SetTotal(total int64) { p.total.Store(total) }

// SetReceived imposta i byte ricevuti.
func (p *Progress) SetReceived(received int64) { p.received.Store(received) }

// Add aggiunge byte ricevuti.
func (p *Progress) Add(n int64) { p.received.Add(n) }

// SetFraction imposta la parte completata, per i flussi di dimensione ignota.
func (p *Progress) SetFraction(value float64) { p.permille.Store(int64(min(1, max(0, value)) * 1000)) }

// Read restituisce byte ricevuti, dimensione (0 se ignota) e percentuale.
func (p *Progress) Read() (received, total int64, percent float64) {
	received, total = p.received.Load(), p.total.Load()
	if total > 0 {
		return received, total, min(100, float64(received)/float64(total)*100)
	}
	return received, 0, float64(p.permille.Load()) / 10
}
