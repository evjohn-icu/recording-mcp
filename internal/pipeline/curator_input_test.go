package pipeline

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"

	"recordingmcp/internal/semantic"
)

func seedTopic(t *testing.T, db *sql.DB, id string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO topics(id,title) VALUES(?,?)`, id, "title "+id); err != nil {
		t.Fatalf("insert topic %s: %v", id, err)
	}
}

func seedTurn(t *testing.T, db *sql.DB, id string) {
	t.Helper()
	if _, err := db.Exec(
		`INSERT INTO turns(id,conversation_id,recording_id,segment_index,content,source_sha256,transcript_version,original_turn_id,turn_json)
		 VALUES(?,'conv','rec',0,'text','sha','v1',?, '{}')`, id, id); err != nil {
		t.Fatalf("insert turn %s: %v", id, err)
	}
}

func seedCuratorInput(t *testing.T, db *sql.DB) {
	t.Helper()
	seedConversationVersion(t, db, "curator:target", "v1")
	seedConversationVersion(t, db, "curator:other", "v1")
	statements := []string{
		`INSERT INTO recordings(id,conversation_id,source_file,source_sha256,duration_ms,absolute_time_known) VALUES('rec:seed','curator:target','synthetic','sha',1000,0)`,
		`INSERT INTO topics(id,title) VALUES('topic:target','门禁设备'),('topic:other','门禁方案'),('topic:unpublished','未发布秘密')`,
		`INSERT INTO turns(id,conversation_id,recording_id,segment_index,content,source_sha256,transcript_version,original_turn_id,turn_json) VALUES('ct','curator:target','rec:seed',0,'target speech','sha','r1','ct','{}'),('co','curator:other','rec:seed',1,'other speech','sha','r1','co','{}'),('ca','curator:target','rec:seed',2,'ambient','sha','r1','ca','{}')`,
		`INSERT INTO turn_classes(turn_id,class,subtype,method,created_at) VALUES('ca','ambient','media','rule',0)`,
		`INSERT INTO notes(id,conversation_id,kind,summary,topic_ids_json,claim_mode,interpretation_note,annotation_version) VALUES('nt','curator:target','observation','门禁项目目标','["topic:target"]','inference','','v1'),('no','curator:other','observation','门禁项目方案','["topic:other"]','inference','','v1'),('na','curator:target','observation','ambient-secret','["topic:target"]','inference','','v1'),('ns','curator:target','observation','stale-secret','["topic:target"]','inference','','v1')`,
		`INSERT INTO note_evidence(note_id,turn_id,ordinal) VALUES('nt','ct',0),('no','co',0),('na','ct',0),('na','ca',1),('ns','ct',0)`,
		`INSERT INTO derived_artifacts(kind,artifact_id,conversation_id,stale,stale_reason,stale_at) VALUES('note','ns','curator:target',1,'superseded',0)`,
	}
	for _, q := range statements {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

func TestBuildCuratorInputExcludesStaleAmbientAndUnpublished(t *testing.T) {
	db, _ := openTestDBAndStore(t)
	seedCuratorInput(t, db)
	in, err := BuildCuratorInput(context.Background(), db, "curator:target", "v1", nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(in)
	for _, secret := range []string{"ambient-secret", "stale-secret", "未发布秘密"} {
		if strings.Contains(string(b), secret) {
			t.Fatalf("excluded note leaked: %s", b)
		}
	}
	if in.Version != "curator-input-v1" || in.SemanticStatus != "not_configured" || len(in.TargetEvidence) != 1 || len(in.OtherEvidence) != 1 || len(in.AllowedEvidenceTurnIDs) != 2 {
		t.Fatalf("input=%s", b)
	}
}

type editingCuratorRetriever struct{ db *sql.DB }

func (r editingCuratorRetriever) Ready(context.Context) (bool, error) { return true, nil }
func (r editingCuratorRetriever) Describe() string                    { return "synthetic/test" }
func (r editingCuratorRetriever) Search(ctx context.Context, _ string, _ semantic.SearchOptions) ([]semantic.SemanticHit, error) {
	_, err := r.db.ExecContext(ctx, `UPDATE notes SET annotation_version='v2' WHERE id='nt'`)
	return nil, err
}
func TestCuratorInputFingerprintChangesOnSourceEdit(t *testing.T) {
	db, _ := openTestDBAndStore(t)
	seedCuratorInput(t, db)
	_, err := BuildCuratorInput(context.Background(), db, "curator:target", "v1", editingCuratorRetriever{db})
	if err == nil || err.Error() != "curator input sources changed" {
		t.Fatalf("error=%v", err)
	}
}
