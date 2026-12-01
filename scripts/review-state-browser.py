#!/usr/bin/env python3
"""Exercise profile draft isolation and incremental transcript editing on synthetic API fixtures."""
import asyncio
import json
import os
from pathlib import Path
from playwright.async_api import async_playwright

async def main():
    base = os.environ['BASE_URL'].rstrip('/')
    state = {'profile': 'alpha', 'updated': False, 'expired': False}
    errors = []
    async with async_playwright() as p:
        options = {'headless': True, 'args': ['--no-sandbox', '--no-proxy-server']}
        if os.environ.get('BROWSER_PATH'): options['executable_path'] = os.environ['BROWSER_PATH']
        browser = await p.chromium.launch(**options)
        page = await browser.new_page()
        page.on('pageerror', lambda e: errors.append(str(e)))
        async def api(route):
            req = route.request
            path = req.url.split('?', 1)[0]
            profile = state['profile']
            if path.endswith('/auth-info'):
                body = {'mode': 'profiles', 'profiles': ['alpha', 'beta']}
            elif path.endswith('/profiles/login'):
                state['profile'] = json.loads(req.post_data)['profile']; state['expired'] = False
                body = {'profile': state['profile'], 'csrf_token': 'csrf-' + state['profile']}
            elif path.endswith('/logout'):
                state['profile'] = None
                return await route.fulfill(status=204)
            elif path.endswith('/session'):
                if not profile or state['expired']: return await route.fulfill(status=401, json={'error': {'code': 'unauthorized', 'message': 'expired'}})
                body = {'profile': profile, 'csrf_token': 'csrf-' + profile}
            elif state['expired']:
                return await route.fulfill(status=401, json={'error': {'code': 'unauthorized', 'message': 'expired'}})
            elif path.endswith('/processing'):
                body = {'status': {'analysis_status': 'ready' if state['updated'] else 'pending', 'indexing_status': 'ready'},
                        'jobs': [] if state['updated'] else [{'id': 'j', 'stage': 'asr', 'status': 'running', 'attempt_count': 1, 'max_attempts': 3}],
                        'workers': [], 'phases': [], 'current_stage': 'completed' if state['updated'] else 'asr', 'generator_enabled': False}
            elif path.endswith('/transcript-source'):
                body = {'conversation_id': 'shared', 'recording_id': 'r', 'segment_id': 's',
                        'result': {'source': {'transcript_revision': 'rev-1'}, 'turns': [{'id': 'original', 'original_index': 1, 'text': 'source words'}]}}
            elif path.endswith('/turns'):
                turns = [{'id': 'turn-1', 'kind': 'turn', 'content': 'source words', 'recording_id': 'r', 'conversation_id': 'shared',
                          'global_start_ms': 0, 'global_end_ms': 1000, 'speaker_scoped_id': None, 'evidence_turn_ids': []}]
                if state['updated']: turns.append({**turns[0], 'id': 'turn-2', 'content': 'new source words'})
                body = {'items': turns, 'next_offset': None}
            elif path.endswith('/conversations/shared'):
                body = {'conversation_id': 'shared', 'title': 'Synthetic shared source', 'annotation_version': 'v1', 'annotation_basis': '', 'summary': '',
                        'recording_started_at': None, 'recordings': [{'recording_id': 'r', 'started_at': None, 'local_audio': 'unavailable', 'absolute_time_known': False}],
                        'topics': [], 'notes': [{'note_id': 'n', 'row_id': 'n', 'kind': 'observation', 'summary': profile + ' note', 'topic_ids': [],
                        'evidence_turn_ids': ['turn-1'], 'annotation_version': 'v1', 'edited': False}],
                        'processing': {'conversation_id': 'shared', 'received_segments': 2 if state['updated'] else 1, 'original_turns': 2 if state['updated'] else 1,
                        'analysis_status': 'ready' if state['updated'] else 'pending', 'indexing_status': 'ready'}}
            elif path.endswith('/annotations/history'): body = {'revisions': []}
            elif path.endswith('/highlights'): body = {'contract_version': 'memory-highlights-v1', 'highlights': []}
            else: body = {}
            await route.fulfill(json=body)
        await page.route('**/api/**', api)
        await page.goto(base + '/c/shared', wait_until='networkidle')
        try:
            await page.get_by_role('tab', name='AI 归纳', exact=True).click(timeout=8000)
        except Exception as exc:
            raise AssertionError({'errors': errors, 'body': await page.locator('body').inner_text()}) from exc
        await page.get_by_role('button', name='编辑', exact=True).click()
        await page.locator('.note-editor textarea').fill('alpha private draft')
        await page.get_by_role('tab', name='历史', exact=True).click()
        await page.get_by_role('tab', name='AI 归纳', exact=True).click()
        assert await page.locator('.note-editor textarea').input_value() == 'alpha private draft'
        await page.get_by_role('button', name='退出登录', exact=True).click()
        await page.locator('#auth-profile').select_option('beta')
        await page.locator('#auth-credential').fill('synthetic-password')
        await page.get_by_role('button', name='进入', exact=True).click()
        await page.get_by_role('tab', name='AI 归纳', exact=True).click()
        await page.locator('.note-summary').filter(has_text='beta note').wait_for()
        assert await page.locator('.note-editor textarea').count() == 0
        assert 'alpha private draft' not in await page.locator('body').inner_text()
        await page.get_by_role('tab', name='转写', exact=True).click()
        await page.locator('details.turn-more summary').first.click()
        await page.get_by_role('button', name='纠正转写', exact=True).first.click()
        field = page.locator('.correction-field textarea').first
        await field.fill('unsaved correction')
        state['updated'] = True
        await page.evaluate("document.dispatchEvent(new Event('visibilitychange'))")
        await page.locator('.turn-row').filter(has_text='new source words').wait_for(timeout=15000)
        assert await field.input_value() == 'unsaved correction'
        artifact = os.environ.get('BROWSER_ARTIFACT_DIR')
        if artifact:
            Path(artifact).mkdir(parents=True, exist_ok=True)
            await page.screenshot(path=str(Path(artifact) / 'review-editor.png'), full_page=True)
        state['expired'] = True
        await page.evaluate("document.dispatchEvent(new Event('visibilitychange'))")
        # Visibility resumes a fresh authenticated read even after terminal
        # polling stopped. Its 401 must evict local state immediately.
        await page.locator('#auth-credential').wait_for(timeout=5000)
        assert await page.locator('.note-editor textarea').count() == 0
        assert not errors, errors
        artifact = os.environ.get('BROWSER_ARTIFACT_DIR')
        if artifact:
            Path(artifact).mkdir(parents=True, exist_ok=True)
            await page.screenshot(path=str(Path(artifact) / 'review-state.png'))
        print(json.dumps({'status': 'PASS', 'synthetic_api_fixture': True, 'cases': ['same-session-draft-restore', 'cross-profile-draft-isolation', 'incremental-asr-preserves-correction', 'unauthorized-clears-session'], 'page_errors': errors}))
        await browser.close()

if __name__ == '__main__': asyncio.run(main())
