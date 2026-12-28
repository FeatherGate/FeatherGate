package app

import (
	"context"
	"errors"
	"net/http"
	"testing"
)

func TestConfigSettingsPreserveProductionUploadTimeout(t *testing.T) {
	ctx := context.Background()
	for _, operation := range []string{"settings", "import"} {
		t.Run(operation, func(t *testing.T) {
			store := testStore(t)
			server := testServer(t, store)
			settings := importTestDocument().Settings
			settings.Timeouts["request_body"] = 987
			if err := store.updateSettings(ctx, settings); err != nil {
				t.Fatal(err)
			}
			// A newly decoded old-client document omits the upload field.
			settings = importTestDocument().Settings
			var err error
			if operation == "settings" {
				err = store.updateSettings(ctx, settings)
			} else {
				doc := configDocument{Version: 1, Settings: settings}
				_, err = store.applyConfigImport(ctx, mustImportRevision(t, store, doc), doc, nil, false)
			}
			if err != nil {
				t.Fatal(err)
			}
			var saved map[string]int
			if err = store.GetSetting(ctx, "timeouts", &saved); err != nil || saved["request_body"] != 987 {
				t.Fatalf("old-client save changed upload timeout: %+v, %v", saved, err)
			}
			exported, err := server.exportConfig(ctx)
			if err != nil || exported.Settings.Timeouts["request_body"] != 987 {
				t.Fatalf("export lost upload timeout: %+v, %v", exported.Settings.Timeouts, err)
			}
			fresh := testStore(t)
			if _, err = fresh.applyConfigImport(ctx, mustImportRevision(t, fresh, exported), exported, nil, false); err != nil {
				t.Fatal(err)
			}
			if err = fresh.GetSetting(ctx, "timeouts", &saved); err != nil || saved["request_body"] != 987 {
				t.Fatalf("round-trip changed upload timeout: %+v, %v", saved, err)
			}
		})
	}
}

func TestConfigImportProductionUploadTimeoutValidation(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	settings := importTestDocument().Settings
	initial := configDocument{Version: 1, Settings: settings}
	if _, err := store.applyConfigImport(ctx, mustImportRevision(t, store, initial), initial, nil, false); err != nil {
		t.Fatal(err)
	}
	var saved map[string]int
	if err := store.GetSetting(ctx, "timeouts", &saved); err != nil || saved["request_body"] != defaultRequestBodyTimeoutSeconds {
		t.Fatalf("legacy import missed default upload timeout: %+v, %v", saved, err)
	}
	for _, seconds := range []int{0, 3601} {
		revision := mustConfigRevision(t, store)
		settings = importTestDocument().Settings
		settings.Timeouts["request_body"] = seconds
		doc := configDocument{Version: 1, Settings: settings}
		for _, operation := range []string{"settings", "preview", "import"} {
			var err error
			switch operation {
			case "settings":
				err = store.updateSettings(ctx, settings)
			case "preview":
				_, err = store.previewConfigImport(ctx, doc, false)
			case "import":
				bound := bindInvalidImport(t, revision, doc, false)
				_, err = store.applyConfigImport(ctx, bound, doc, nil, false)
			}
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.Status != http.StatusBadRequest {
				t.Fatalf("%s accepted upload timeout %d: %v", operation, seconds, err)
			}
			if mustConfigRevision(t, store) != revision {
				t.Fatalf("%s changed settings after invalid upload timeout", operation)
			}
		}
	}
	// A partial import without a timeout section does not rewrite stored values.
	partial := configDocument{Version: 1}
	if _, err := store.applyConfigImport(ctx, mustImportRevision(t, store, partial), partial, nil, false); err != nil {
		t.Fatal(err)
	}
	if err := store.GetSetting(ctx, "timeouts", &saved); err != nil || saved["request_body"] != defaultRequestBodyTimeoutSeconds {
		t.Fatalf("partial import changed upload timeout: %+v, %v", saved, err)
	}
}

func TestConfigRevisionCoversEveryImportedTable(t *testing.T) {
	ctx := context.Background()
	for _, query := range []string{
		`UPDATE providers SET note='revision fixture'`,
		`UPDATE provider_models SET metadata_json='{"revision_fixture":true}'`,
		`UPDATE routes SET enabled=0`,
		`UPDATE model_groups SET enabled=1`,
		`UPDATE model_group_routes SET position=position+1`,
		`UPDATE downstream_keys SET permission_mode='all'`,
		`UPDATE downstream_key_models SET model_id='revision-fixture'`,
		`UPDATE settings SET value_json='{"metadata_days":31}' WHERE key='retention'`,
	} {
		t.Run(query, func(t *testing.T) {
			store := testStore(t)
			doc := importTestDocument()
			if _, err := store.applyConfigImport(ctx, mustImportRevision(t, store, doc), doc, nil, false); err != nil {
				t.Fatal(err)
			}
			revision := mustConfigRevision(t, store)
			// Keep timestamps fixed to verify content and membership hashing.
			if _, err := store.db.ExecContext(ctx, query); err != nil {
				t.Fatal(err)
			}
			if mustConfigRevision(t, store) == revision {
				t.Fatal("configuration revision missed a table content change")
			}
		})
	}
}
