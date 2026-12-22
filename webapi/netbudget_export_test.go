package webapi

// NetBudgetUsageForTest reports the network budget of w's page: charged
// and reserved bytes, requests in flight and queued, open WebSockets.
func (w *Window) NetBudgetUsageForTest() (held, reserved int64, inflight, queued, ws int) {
	b := w.netBudget()
	held, reserved, inflight, queued = b.usage()
	b.mu.Lock()
	ws = b.ws
	b.mu.Unlock()
	return
}

// SetNetBudgetLimitForTest changes the byte budget of w's page.
func (w *Window) SetNetBudgetLimitForTest(n int64) {
	b := w.netBudget()
	b.mu.Lock()
	b.limit = n
	b.mu.Unlock()
}

// SetWSSendLimitForTest lowers the WebSocket send queue limit; the
// returned function restores it.
func SetWSSendLimitForTest(n int64) func() {
	old := wsSendLimit.Swap(n)
	return func() { wsSendLimit.Store(old) }
}

// Network limits, for tests.
const (
	NetMaxInflightForTest  = netMaxInflight
	NetMaxPerHostForTest   = netMaxPerHost
	WSMaxPerHostForTest    = wsMaxPerHost
	WSMaxPendingForTest    = wsMaxPending
	WSMaxMessageForTest    = wsMaxMessage
	TimerPassMaxForTest    = timerPassMax
	TimerPassBudgetForTest = timerPassBudget
	NetBudgetBytesForTest  = netBudgetBytes
)

// WSTargetForTest applies the WebSocket network policy of w to a ws:
// URL (Mixed Content, HSTS) and returns the URL webapi would dial.
func (w *Window) WSTargetForTest(u string) (string, error) {
	rec, ok := parseURL(u, nil)
	if !ok {
		return "", errWSLimit
	}
	r, err := w.wsTargetURL(rec)
	if err != nil {
		return "", err
	}
	return r.String(), nil
}
