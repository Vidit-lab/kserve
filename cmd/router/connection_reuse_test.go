/*
Copyright 2026 The KServe Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

	http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
)

// TestCallServiceReusesConnectionsUnderConcurrency checks that concurrent
// graph requests reuse the router's connections to a step instead of opening
// a new TCP connection for most calls.
func TestCallServiceReusesConnectionsUnderConcurrency(t *testing.T) {
	const workers = 32
	const requestsPerWorker = 25

	var newConns atomic.Int64
	model := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"predictions": [1]}`))
	}))
	model.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			newConns.Add(1)
		}
	}
	model.Start()
	defer model.Close()

	graph := v1alpha1.InferenceGraphSpec{
		Nodes: map[string]v1alpha1.InferenceRouter{
			v1alpha1.GraphRootNodeName: {
				RouterType: v1alpha1.Sequence,
				Steps: []v1alpha1.InferenceStep{{
					StepName:        "model",
					InferenceTarget: v1alpha1.InferenceTarget{ServiceURL: model.URL},
				}},
			},
		},
	}
	inferenceGraph = &graph
	defer func() { inferenceGraph = nil }()

	var wg sync.WaitGroup
	var failures atomic.Int64
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range requestsPerWorker {
				rec := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"instances": [1]}`))
				graphHandler(rec, req)
				if rec.Code != http.StatusOK {
					failures.Add(1)
				}
			}
		}()
	}
	wg.Wait()

	require.Zero(t, failures.Load())
	total := int64(workers * requestsPerWorker)
	t.Logf("%d step calls opened %d connections", total, newConns.Load())
	// At most one connection per concurrent caller, with some slack.
	assert.LessOrEqual(t, newConns.Load(), int64(2*workers),
		"router opened %d connections for %d step calls; idle connections are not being reused", newConns.Load(), total)
}
