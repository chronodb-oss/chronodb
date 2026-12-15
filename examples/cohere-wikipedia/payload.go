package main

// DefaultValidFromUnix is the default ValidFrom for Cohere Wikipedia rows (per showcase spec).
const DefaultValidFromUnix = 1701388800

// payloadDoc is stored in Edge.Payload for display after search.
type payloadDoc struct {
	Title string `json:"title"`
	Text  string `json:"text"`
	URL   string `json:"url"`
	ID    string `json:"id,omitempty"`
}
