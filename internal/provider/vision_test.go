package provider

import "testing"

func TestDiscoverAdvertisedImageInput(t *testing.T) {
	d, err := parseModels([]byte(`{"data":[{"id":"a","input_modalities":["text","image"]},{"id":"b","input_modalities":["text"]},{"id":"unknown"}]}`))
	if err != nil || len(d.Models) != 3 || d.Models[0].VisionInput == nil || !*d.Models[0].VisionInput || d.Models[1].VisionInput == nil || *d.Models[1].VisionInput || d.Models[2].VisionInput != nil {
		t.Fatal("incorrect declared vision capability", err)
	}
}
