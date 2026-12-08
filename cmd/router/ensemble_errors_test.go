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
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
)

// plainTextStep mimics what a gateway or proxy in front of a model sends back
// when the model is unavailable: a non-JSON body with an error status.
func plainTextStep(status int, body string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
}

func jsonStep(body string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
}

func runEnsemble(t *testing.T, steps []v1alpha1.InferenceStep) *httptest.ResponseRecorder {
	t.Helper()
	inferenceGraph = &v1alpha1.InferenceGraphSpec{
		Nodes: map[string]v1alpha1.InferenceRouter{
			v1alpha1.GraphRootNodeName: {RouterType: v1alpha1.Ensemble, Steps: steps},
		},
	}
	t.Cleanup(func() { inferenceGraph = nil })
	rec := httptest.NewRecorder()
	graphHandler(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"instances": [1]}`)))
	return rec
}

// A soft step that fails with a non-JSON body must not fail the whole
// ensemble: soft dependencies are allowed to fail.
func TestEnsembleSoftStepWithNonJSONErrorDoesNotFailGraph(t *testing.T) {
	primary := jsonStep(`{"predictions": [1]}`)
	defer primary.Close()
	optional := plainTextStep(http.StatusServiceUnavailable, "no healthy upstream")
	defer optional.Close()

	rec := runEnsemble(t, []v1alpha1.InferenceStep{
		{StepName: "primary", InferenceTarget: v1alpha1.InferenceTarget{ServiceURL: primary.URL}},
		{StepName: "optional", InferenceTarget: v1alpha1.InferenceTarget{ServiceURL: optional.URL}},
	})

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var response map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	assert.Equal(t, map[string]interface{}{"predictions": []interface{}{float64(1)}}, response["primary"])
	assert.Equal(t, "no healthy upstream", response["optional"])
}

// A hard step that fails with a non-JSON body must surface its own status
// code, as it does for JSON bodies, so clients can tell a 503 from a router bug.
func TestEnsembleHardStepWithNonJSONErrorKeepsStatus(t *testing.T) {
	primary := jsonStep(`{"predictions": [1]}`)
	defer primary.Close()
	required := plainTextStep(http.StatusServiceUnavailable, "upstream connect error")
	defer required.Close()

	rec := runEnsemble(t, []v1alpha1.InferenceStep{
		{StepName: "required", InferenceTarget: v1alpha1.InferenceTarget{ServiceURL: required.URL}, Dependency: v1alpha1.Hard},
		{StepName: "primary", InferenceTarget: v1alpha1.InferenceTarget{ServiceURL: primary.URL}},
	})

	assert.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
	assert.Equal(t, "upstream connect error", rec.Body.String())
}

// A successful step that returns a non-JSON body (for example plain text from
// a custom model) is kept in the merged response instead of failing the graph.
func TestEnsembleStepWithNonJSONSuccessIsMerged(t *testing.T) {
	primary := jsonStep(`{"predictions": [1]}`)
	defer primary.Close()
	text := plainTextStep(http.StatusOK, "positive")
	defer text.Close()

	rec := runEnsemble(t, []v1alpha1.InferenceStep{
		{StepName: "primary", InferenceTarget: v1alpha1.InferenceTarget{ServiceURL: primary.URL}},
		{StepName: "text", InferenceTarget: v1alpha1.InferenceTarget{ServiceURL: text.URL}},
	})

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var response map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	assert.Equal(t, "positive", response["text"])
}
