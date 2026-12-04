package agent

type resultCache struct {
	results     map[string]*promptRequest
	resultOrder []string
	resultLimit int
}

func (m *resultCache) storeResultLocked(req *promptRequest, result PromptResult, err error) {
	req.result = result
	req.err = err
	m.results[req.id] = req
	m.resultOrder = append(m.resultOrder, req.id)
	for len(m.resultOrder) > m.resultLimit {
		delete(m.results, m.resultOrder[0])
		m.resultOrder = m.resultOrder[1:]
	}
}

func (c *resultCache) lookup(id string) (PromptResult, error, bool) {
	req, ok := c.results[id]
	if !ok {
		return PromptResult{}, nil, false
	}
	return req.result, req.err, true
}
