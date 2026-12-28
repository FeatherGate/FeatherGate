package app

import (
	"fmt"
	"strings"
	"testing"
)

func TestValidateChatRequestImageLimits(t *testing.T) {
	var parts []string
	for i := 0; i < 100; i++ {
		parts = append(parts, fmt.Sprintf(`{"type":"image_url","image_url":{"url":"data:image/png;base64,%s"}}`, testPNGBase64))
	}
	body100 := fmt.Sprintf(`{"model":"public-model","messages":[{"role":"user","content":[%s]}]}`, strings.Join(parts, ","))
	req, err := ValidateChatRequest([]byte(body100))
	if err != nil {
		t.Fatalf("expected 100 images to pass validation, got: %v", err)
	}
	if !req.RequiresImage {
		t.Fatalf("expected RequiresImage to be true")
	}

	parts = append(parts, fmt.Sprintf(`{"type":"image_url","image_url":{"url":"data:image/png;base64,%s"}}`, testPNGBase64))
	body101 := fmt.Sprintf(`{"model":"public-model","messages":[{"role":"user","content":[%s]}]}`, strings.Join(parts, ","))
	_, err = ValidateChatRequest([]byte(body101))
	if err == nil {
		t.Fatalf("expected 101 images to fail validation, but succeeded")
	}
	apiErr, ok := err.(*APIError)
	if !ok || apiErr.Code != "too_many_image_parts" {
		t.Fatalf("expected too_many_image_parts error, got: %#v", err)
	}
	if !strings.Contains(apiErr.Message, "at most 100 image_url parts are allowed") {
		t.Fatalf("unexpected message: %s", apiErr.Message)
	}
}
