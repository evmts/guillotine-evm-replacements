// Linux benchmark build only. SIGUSR2 is sent after the driver has stopped.
// RTLD_NOLOAD ensures no library can be activated by a receipt request.
package stateful

import (
	"encoding/json"
	"os"
	"os/signal"
	"syscall"
)

func init() {
	p := os.Getenv("FINAL_RECEIPT")
	if p == "" {
		return
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGUSR2)
	go func() {
		<-sig
		m, err := ExecutionStats()
		if err != nil {
			panic(err)
		}
		f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			panic(err)
		}
		if json.NewEncoder(f).Encode(m) != nil || f.Close() != nil {
			panic("receipt")
		}
	}()
}
