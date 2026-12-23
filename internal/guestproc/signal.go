package guestproc

// freebsdSignal is FreeBSD's number for a signal by Linux's, which is what
// the host names signals by: from SIGBUS on, some differ. 0, which signals
// nothing, is one that FreeBSD lacks: SIGSTKFLT and SIGPWR.
func freebsdSignal(n int) int {
	const linuxRTMin, freebsdRTMin, freebsdRTMax = 34, 65, 126
	switch n {
	case 7: // BUS
		return 10
	case 10: // USR1
		return 30
	case 12: // USR2
		return 31
	case 16, 30:
		return 0
	case 17: // CHLD
		return 20
	case 18: // CONT
		return 19
	case 19: // STOP
		return 17
	case 20: // TSTP
		return 18
	case 23: // URG
		return 16
	case 29: // IO
		return 23
	case 31: // SYS
		return 12
	}
	if n >= linuxRTMin {
		return min(freebsdRTMin+n-linuxRTMin, freebsdRTMax)
	}
	return n
}
