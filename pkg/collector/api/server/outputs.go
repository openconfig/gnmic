package apiserver

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/gorilla/mux"
	"github.com/openconfig/gnmic/pkg/outputs"
)

// get all outputs
// curl command:
// curl http://localhost:8080/api/v1/outputs
func (s *Server) handleConfigOutputsGet(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	id := vars["id"]
	if id == "" {
		outputs, err := s.store.Config.List(r.Context(), "outputs")
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(APIErrors{Errors: []string{err.Error()}})
			return
		}
		err = json.NewEncoder(w).Encode(outputs)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(APIErrors{Errors: []string{err.Error()}})
			return
		}
	} else {
		output, ok, err := s.store.Config.Get(r.Context(), "outputs", id)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(APIErrors{Errors: []string{err.Error()}})
			return
		}
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(APIErrors{Errors: []string{"output not found"}})
			return
		}
		err = json.NewEncoder(w).Encode(output)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(APIErrors{Errors: []string{err.Error()}})
			return
		}
	}
}

// sample body:
//
//	{
//		"name": "output1",
//		"type": "file",
//		"filename": "output.txt"
//	}
//
// curl command:
// curl --request POST -H "Content-Type: application/json" \
// -d '{"name": "output1", "type": "file", "filename": "output.txt"}' \
// http://localhost:8080/api/v1/outputs
func (s *Server) handleConfigOutputsPost(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(APIErrors{Errors: []string{err.Error()}})
		return
	}
	defer r.Body.Close()

	cfg := map[string]any{}
	err = json.Unmarshal(body, &cfg)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(APIErrors{Errors: []string{err.Error()}})
		return
	}
	if cfg == nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(APIErrors{Errors: []string{"invalid output config"}})
		return
	}
	outputName, ok := cfg["name"].(string)
	if !ok {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(APIErrors{Errors: []string{"output name is required"}})
		return
	}
	if outputName == "" {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(APIErrors{Errors: []string{"output name is required"}})
		return
	}
	outputType, ok := cfg["type"].(string)
	if !ok || outputType == "" {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(APIErrors{Errors: []string{"output type is required"}})
		return
	}
	initializer := outputs.Outputs[outputType]
	if initializer == nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(APIErrors{Errors: []string{fmt.Sprintf("unknown output type: %q", outputType)}})
		return
	}
	impl := initializer()
	err = impl.Validate(cfg)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(APIErrors{Errors: []string{err.Error()}})
		return
	}
	s.applyLock.RLock()
	defer s.applyLock.RUnlock()
	evps, ok := cfg["event-processors"].([]string)
	if ok {
		for _, ep := range evps {
			_, ok, err := s.store.Config.Get(r.Context(), "processors", ep)
			if err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				json.NewEncoder(w).Encode(APIErrors{Errors: []string{err.Error()}})
				return
			}
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				json.NewEncoder(w).Encode(APIErrors{Errors: []string{fmt.Sprintf("event processor %s not found", ep)}})
				return
			}
		}
	}
	_, err = s.store.Config.Set(r.Context(), "outputs", outputName, cfg)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(APIErrors{Errors: []string{err.Error()}})
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (s *Server) handleConfigOutputsProcessorsPatch(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusNotImplemented)
	json.NewEncoder(w).Encode(APIErrors{Errors: []string{"not implemented"}})
}

func (s *Server) handleConfigOutputsDelete(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	id := vars["id"]
	s.applyLock.RLock()
	defer s.applyLock.RUnlock()
	// The outputs manager stops the output when it sees the delete. Stopping
	// it from here could close it in the middle of an update.
	_, _, err := s.store.Config.Delete(r.Context(), "outputs", id)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(APIErrors{Errors: []string{err.Error()}})
		return
	}
	w.WriteHeader(http.StatusOK)
}
