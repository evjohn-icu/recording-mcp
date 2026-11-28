import json
import os
from pathlib import Path
import subprocess
import tempfile
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

ROOT = Path(__file__).resolve().parents[1]


class CuratorContract(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.calls = 0
        self.proposals = []
        owner = self

        class Endpoint(BaseHTTPRequestHandler):
            def do_POST(self):
                owner.calls += 1
                self.rfile.read(int(self.headers['Content-Length']))
                self.send_response(200)
                self.end_headers()
                self.wfile.write(json.dumps({'choices': [{'message': {'content': json.dumps({'proposals': owner.proposals})}}]}).encode())

            def log_message(self, *_args):
                pass

        self.server = ThreadingHTTPServer(('127.0.0.1', 0), Endpoint)
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()
        self.addCleanup(self.server.server_close)
        self.addCleanup(self.server.shutdown)

    def payload(self):
        def topic(id, date):
            return {'id': id, 'title': id, 'conversation_ids': [id], 'conversation_titles': [id], 'lexical_rank': 0, 'semantic_rank': 0,
                    'earliest_mentioned_at': date, 'latest_mentioned_at': date}
        def evidence(id, turn):
            return {'source_note_id': id, 'source_note_version': 'v1', 'topic_ids': [id], 'kind': 'observation', 'summary': id,
                    'evidence_turn_ids': [turn]}
        return {'version': 'curator-input-v1', 'conversation_id': 'target', 'annotation_version': 'v1', 'source_fingerprint': 'f' * 64,
                'semantic_status': 'not_configured', 'truncated': False,
                'target_topics': [topic('target', '2026-01-02T00:00:00Z')], 'target_evidence': [evidence('target', 't1')],
                'other_topics': [topic('other', '2026-01-01T00:00:00Z')], 'other_evidence': [evidence('other', 't2')],
                'allowed_evidence_turn_ids': ['t1', 't2']}

    def proposal(self):
        return {'kind': 'topic_link', 'from_topic_id': 'target', 'to_topic_id': 'other', 'relation': 'same_topic',
                'reason': '共同项目', 'evidence_turn_ids': ['t1', 't2'], 'confidence': .7}

    def run_curator(self, payload=None, missing=False, raw=None):
        source = self.root / 'input.json'
        if not missing:
            source.write_bytes(raw if raw is not None else json.dumps(payload or self.payload()).encode())
        out = self.root / 'proposals.json'
        env = {**os.environ, 'CONTEXT_CURATE_CONVERSATION': 'target', 'CONTEXT_CURATE_VERSION': 'v1', 'CONTEXT_PROPOSALS': str(out),
               'CURATOR_MODEL_URL': f'http://127.0.0.1:{self.server.server_port}/v1/chat/completions', 'HTTPS_PROXY': '', 'HTTP_PROXY': '', 'NO_PROXY': '*'}
        env.pop('CONTEXT_CURATE_INPUT', None)
        if not missing:
            env['CONTEXT_CURATE_INPUT'] = str(source)
        result = subprocess.run(['python3', str(ROOT / 'scripts/curator.py')], env=env, capture_output=True, text=True, timeout=10)
        return result, json.loads(out.read_text()) if out.exists() else None

    def test_missing_input_and_invalid_version_fail_before_model(self):
        result, _ = self.run_curator(missing=True)
        self.assertNotEqual(result.returncode, 0)
        payload = self.payload(); payload['version'] = 'wrong'
        result, _ = self.run_curator(payload)
        self.assertNotEqual(result.returncode, 0)
        for raw in [b'\xff', b'{', b' ' * (2 * 1024 * 1024 + 1)]:
            result, _ = self.run_curator(raw=raw)
            self.assertNotEqual(result.returncode, 0)
        self.assertEqual(self.calls, 0)

    def test_empty_input_skips_model(self):
        payload = self.payload(); payload['other_topics'] = []; payload['other_evidence'] = []; payload['allowed_evidence_turn_ids'] = ['t1']
        result, out = self.run_curator(payload)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(out, {'proposals': []})
        self.assertEqual(self.calls, 0)

    def test_invalid_proposals_fail_without_clipping(self):
        for change in [{'evidence_turn_ids': ['t1', 't2', 'invented']}, {'to_topic_id': 'target'}, {'confidence': float('nan')},
                       {'evidence_turn_ids': ['t1']}, {'confidence': 2}, {'reason': '长' * 501}]:
            with self.subTest(change=change):
                self.proposals = [{**self.proposal(), **change}]
                result, _ = self.run_curator()
                self.assertNotEqual(result.returncode, 0)

    def test_directed_relation_requires_timestamps(self):
        self.proposals = [{**self.proposal(), 'from_topic_id': 'other', 'to_topic_id': 'target', 'relation': 'update'}]
        payload = self.payload(); payload['other_topics'][0]['earliest_mentioned_at'] = None
        result, _ = self.run_curator(payload)
        self.assertNotEqual(result.returncode, 0)
        result, out = self.run_curator()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(out['proposals'][0]['from_topic_id'], 'other')
        self.proposals = [{**self.proposal(), 'relation': 'follow_up'}]
        result, _ = self.run_curator()
        self.assertNotEqual(result.returncode, 0)

    def test_valid_proposal_preserves_all_evidence(self):
        self.proposals = [self.proposal()]
        result, out = self.run_curator()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(out, {'proposals': self.proposals})


if __name__ == '__main__':
    unittest.main()
