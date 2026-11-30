#!/usr/bin/env python3
"""Synthetic usability checks; all API requests are intercepted."""
import argparse
import asyncio
import json
import os
from pathlib import Path
from urllib.parse import urlparse
from playwright.async_api import async_playwright, expect

BASE = os.environ.get('BASE_URL', 'http://127.0.0.1:5173').rstrip('/')
OUT = Path(os.environ.get('BROWSER_ARTIFACT_DIR', '/tmp/recording-usability-step'))

async def test_homepage(page):
    requests = []
    async def route_api(route):
        path = urlparse(route.request.url).path
        if not path.startswith('/api/'):
            await route.continue_()
            return
        requests.append(route.request.url)
        if path == '/api/session':
            data = {'authenticated': True, 'csrf_token': 'synthetic', 'profile': 'fixture'}
        elif path == '/api/conversations':
            data = {'items': [], 'next_cursor': None}
        elif path == '/api/capabilities':
            data = {'version': '1', 'asr': {'provider': 'off', 'configured': False, 'available': False, 'worker_available': False, 'vram_total_mb': 0, 'vram_free_mb': 0}, 'import': {'available': False, 'reason': 'import_disabled'}, 'worker': {'alive': False, 'count': 0}, 'generator': {'enabled': False}, 'limits': {'upload_bytes': 2147483648}}
        elif path == '/api/topics':
            data = {'topics': []}
        elif path == '/api/search':
            data = {'hits': [], 'degraded': False}
        else:
            data = {}
        await route.fulfill(json=data)
    await page.route('**/api/**', route_api)
    await page.goto(BASE + '/?started_after=2026-01-01')
    await expect(page).to_have_url(BASE + '/recordings?started_after=2026-01-01')
    await expect(page.get_by_role('heading', name='录音', exact=True)).to_be_visible()
    await expect(page.get_by_text('没有符合筛选条件的录音', exact=True)).to_be_visible()
    await expect(page.get_by_test_id('empty-onboarding')).to_have_count(0)
    await page.locator('.empty-filtered').get_by_role('button', name='清除筛选', exact=True).click()
    await expect(page.get_by_test_id('empty-onboarding')).to_be_visible()
    await expect(page.get_by_role('heading', name='最近录音')).to_be_visible()
    search = page.get_by_label('搜索录音内容', exact=True)
    await search.fill('  ')
    await search.press('Enter')
    await expect(page).to_have_url(BASE + '/recordings')
    assert not any('/api/search' in r for r in requests)
    await search.fill('  fixture 中文  ')
    await search.press('Enter')
    await expect(page).to_have_url(BASE + '/search?q=fixture+%E4%B8%AD%E6%96%87')
    await page.screenshot(path=str(OUT / 'homepage-search.png'))

def capability(available=True, reason='', configured=True, worker=True, asr=True, provider='fixture'):
    return {'version': 'beta', 'asr': {'provider': provider, 'configured': configured, 'available': asr, 'worker_available': asr, 'vram_total_mb': 0, 'vram_free_mb': 0}, 'import': {'available': available, 'reason': reason}, 'worker': {'alive': worker, 'count': int(worker)}, 'generator': {'enabled': False}, 'limits': {'upload_bytes': 2147483648}}

async def test_setup_import_states(page):
    state = {'caps': capability(), 'fail': False, 'profiles_empty': False, 'uploads': 0, 'private': 0}
    async def route_api(route):
        path = urlparse(route.request.url).path
        if not path.startswith('/api/'):
            return await route.continue_()
        if path == '/api/session':
            return await route.fulfill(status=401 if state['profiles_empty'] else 200, json={'authenticated': True, 'csrf_token': 'synthetic', 'profile': 'fixture'})
        if path == '/api/auth-info':
            return await route.fulfill(json={'mode': 'profiles', 'profiles': []})
        if path == '/api/capabilities':
            state['private'] += 1
            return await route.fulfill(status=503 if state['fail'] else 200, json={'error': {'code': 'internal', 'message': 'synthetic outage'}} if state['fail'] else state['caps'])
        if path == '/api/imports':
            state['uploads'] += 1
            return await route.fulfill(status=409, json={'error': {'code': 'asr_unavailable', 'message': 'synthetic ASR unavailable', 'details': {'action': 'restart synthetic'}}})
        return await route.fulfill(json={'items': [], 'topics': [], 'operations': []})
    await page.route('**/api/**', route_api)
    cases = [
        (capability(False, 'import_disabled'), '此服务未开启录音导入', False, ''),
        (capability(False, 'asr_unavailable', configured=False), '还未设置语音转写', False, ''),
        (capability(False, 'asr_unavailable'), '转写器初始化未完成', False, ''),
        (capability(False, 'decoder_unavailable'), '缺少音频解码工具', False, ''),
        (capability(worker=False, asr=False), '后台处理未运行，可先导入排队', True, '导入并等待处理'),
        (capability(asr=False), '后台尚未报告可用转写', True, '导入并等待修复'),
        (capability(), '后台报告转写可用', True, '导入并转写'),
        ({**capability(asr=False), 'asr': {**capability(asr=False)['asr'], 'reason': 'gpu_unavailable'}}, '本机转写需修复', True, '导入并等待修复'),
        ({**capability(asr=False), 'asr': {**capability(asr=False)['asr'], 'reason': 'model_probe_failed'}}, '本机转写需修复', True, '导入并等待修复'),
    ]
    for caps, message, enabled, label in cases:
        state['caps'] = caps
        await page.goto(BASE + '/recordings')
        await page.get_by_test_id('import-file-input').set_input_files({'name': 'synthetic.wav', 'mimeType': 'audio/wav', 'buffer': b'synthetic'})
        await expect(page.get_by_test_id('import-capability')).to_contain_text(message)
        await expect(page.get_by_test_id('import-submit')).to_be_enabled() if enabled else await expect(page.get_by_test_id('import-submit')).to_be_disabled()
        if label:
            await expect(page.get_by_test_id('import-submit')).to_have_text(label)
        await expect(page.get_by_test_id('import-panel')).to_contain_text('演示模式：输出是合成转写')
        if not enabled:
            await expect(page.get_by_test_id('import-panel').get_by_role('link', name='设置语音转写', exact=True)).to_have_attribute('href', '/settings#transcription')
    state['fail'] = True
    await page.get_by_test_id('import-panel').get_by_role('button', name='重新检查').click()
    await expect(page.get_by_test_id('import-capability')).to_contain_text('无法读取转写状态')
    await expect(page.get_by_test_id('import-submit')).to_be_disabled()
    await expect(page.get_by_test_id('import-file-name')).to_have_text('synthetic.wav')
    state['fail'] = False
    await page.get_by_test_id('import-panel').get_by_role('button', name='重新检查').click()
    await expect(page.get_by_test_id('import-submit')).to_be_enabled()
    await page.get_by_test_id('import-submit').click()
    await expect(page.get_by_test_id('import-error')).to_be_visible()
    await expect(page.get_by_test_id('import-file-name')).to_have_text('synthetic.wav')
    assert state['uploads'] == 1
    await expect(page.get_by_test_id('import-error').get_by_role('link')).to_have_attribute('href', '/settings#transcription')
    await page.get_by_test_id('import-error').get_by_role('link').click()
    await expect(page.get_by_role('heading', name='转写设置')).to_be_visible()
    await page.get_by_role('button', name='返回录音', exact=True).click()
    await expect(page.get_by_test_id('import-file-name')).to_have_text('synthetic.wav')
    await expect(page.get_by_test_id('import-submit')).to_be_enabled()
    assert state['uploads'] == 1
    await page.get_by_test_id('import-submit').click()
    await expect(page.get_by_test_id('import-error')).to_be_visible()
    assert state['uploads'] == 2
    del state['caps']['import']
    await page.get_by_test_id('import-panel').get_by_role('button', name='重新检查').click()
    await expect(page.get_by_test_id('import-capability')).to_contain_text('无法确认导入能力，请更新或重启服务')
    await expect(page.get_by_test_id('import-submit')).to_be_disabled()
    state['caps'] = capability(provider='off', configured=False, available=False)
    await page.goto(BASE + '/settings#transcription')
    await expect(page.get_by_role('heading', name='转写设置')).to_be_visible()
    await page.get_by_label('部署方式').select_option('docker')
    await page.get_by_label('转写路径').select_option('local')
    await expect(page.get_by_text('当前容器不包含本机模型运行时，请切换原生部署')).to_be_visible()
    await page.get_by_label('转写路径').select_option('doubao')
    await expect(page.locator('main')).to_contain_text('docker compose up -d --force-recreate web worker')
    await expect(page.locator('main')).to_contain_text('VOLC_API_KEY')
    await page.get_by_label('部署方式').select_option('native')
    await page.get_by_label('转写路径').select_option('local')
    await page.get_by_label('本机模型').select_option('whisper')
    await expect(page.locator('main')).to_contain_text('uv venv --python 3.12 .venv-whisper')
    await expect(page.locator('main')).to_contain_text('--model turbo --dtype float16')
    await expect(page.locator('main')).to_contain_text('--check')
    assert state['uploads'] == 2
    state['profiles_empty'] = True
    private_before = state['private']
    await page.reload()
    await page.get_by_text('创建第一个资料库', exact=True).click()
    await page.get_by_label('资料名', exact=True).fill('invalid;echo')
    await expect(page.locator('.setup-guide pre')).to_have_count(0)
    await page.get_by_label('资料名', exact=True).fill('synthetic-profile')
    await expect(page.locator('main')).to_contain_text('MEMORY_PROFILE_PASSWORD')
    assert state['private'] == private_before

async def test_search_advanced_state(page):
    from urllib.parse import parse_qs
    requests = []
    async def route_api(route):
        parsed = urlparse(route.request.url)
        if not parsed.path.startswith('/api/'):
            return await route.continue_()
        if parsed.path == '/api/session':
            data = {'csrf_token': 'synthetic', 'profile': 'fixture'}
        elif parsed.path == '/api/capabilities':
            data = {**capability(), 'retrieval': {'default_version': 'v1', 'v2_available': True, 'v3_available': False}}
        elif parsed.path == '/api/search/hybrid':
            requests.append(route.request.url)
            data = {'items': [], 'evidence': [], 'degraded': True, 'degrade_reason': 'synthetic semantic unavailable', 'trace': {'semantic': {'indexed': 0, 'hit_ids': []}, 'lexical': {'hit_ids': []}}, 'gaps': [], 'ranking': [], 'conversation_titles': {}, 'sufficiency': {'status': 'unknown', 'evidence_refs': []}}
        elif parsed.path == '/api/search':
            requests.append(route.request.url)
            data = {'hits': [], 'degraded': False}
        else:
            data = {'topics': [], 'operations': []}
        await route.fulfill(json=data)
    await page.route('**/api/**', route_api)
    await page.goto(BASE + '/search?q=first')
    advanced = page.locator('details.search-advanced')
    await expect(advanced).not_to_have_attribute('open', '')
    await expect(page.get_by_label('状态', exact=True)).to_have_count(0)
    await expect(page.get_by_text('没有匹配的结果', exact=True)).to_be_visible()
    count = len(requests)
    await advanced.locator('summary').first.click()
    await expect(advanced).to_have_attribute('open', '')
    assert len(requests) == count
    query = page.get_by_role('searchbox')
    await query.fill('second')
    await page.wait_for_url('**q=second')
    await expect(advanced).to_have_attribute('open', '')
    await advanced.locator('summary').first.click()
    await query.fill('third')
    await page.wait_for_url('**q=third')
    await expect(advanced).not_to_have_attribute('open', '')
    await page.get_by_role('button', name='修改关键词').click()
    await expect(query).to_be_focused()
    await page.goto(BASE + '/search?q=explicit&hybrid=1&retrieval_version=v2&fusion=rrf&topic_id=topic%3Asynthetic')
    await expect(advanced).to_have_attribute('open', '')
    await expect(page.get_by_text('搜索服务部分不可用，结果可能不完整')).to_be_visible()
    await expect(page.get_by_test_id('sufficiency-panel')).to_be_visible()
    params = parse_qs(urlparse(requests[-1]).query)
    assert params['retrieval_version'] == ['v2'] and params['fusion'] == ['raw'], params
    await advanced.locator('summary').first.click()
    await expect(page.get_by_text('搜索服务部分不可用，结果可能不完整')).to_be_visible()
    async with page.expect_response(lambda response: '/api/search/hybrid?' in response.url and 'fusion=rrf' in response.url and 'topic_id=' not in response.url):
        await page.get_by_role('button', name='清除筛选').first.click()
    await page.wait_for_url('**/search?q=explicit&hybrid=1&retrieval_version=v2&fusion=rrf')
    await expect(advanced).not_to_have_attribute('open', '')
    params = parse_qs(urlparse(requests[-1]).query)
    assert params['retrieval_version'] == ['v2'] and params['fusion'] == ['rrf'], params

async def test_turn_more_actions(page):
    turn = {'id': 'turn:synthetic', 'kind': 'turn', 'conversation_id': 'synthetic', 'recording_id': 'rec:synthetic', 'content': 'Synthetic original', 'speaker_scoped_id': 'speaker:A', 'speaker_confirmed': False, 'global_start_ms': None, 'global_end_ms': None, 'audio_status': 'offset_unknown', 'ambient': False}
    status = {'original_turns': 1, 'analysis_status': 'pending', 'indexing_status': 'disabled'}
    async def route_api(route):
        path = urlparse(route.request.url).path
        if not path.startswith('/api/'):
            return await route.continue_()
        if path == '/api/session':
            data = {'csrf_token': 'synthetic', 'profile': 'fixture'}
        elif path == '/api/conversations/synthetic':
            data = {'conversation_id': 'synthetic', 'title': 'Synthetic turn operations', 'annotation_version': '', 'notes': [], 'topics': [], 'recordings': [{'recording_id': 'rec:synthetic', 'local_audio': 'available', 'started_at': None}], 'processing': status}
        elif path.endswith('/turns'):
            data = {'items': [turn], 'next_offset': None}
        elif path.endswith('/processing'):
            data = {'status': status, 'phases': [], 'jobs': [], 'workers': [], 'current_stage': 'completed', 'worker_alive': False, 'generator_enabled': False}
        elif path.endswith('/transcript-source'):
            data = {'conversation_id': 'synthetic', 'recording_id': 'rec:synthetic', 'segment_id': 'segment:synthetic', 'result': {'source': {'transcript_revision': 'r1'}, 'turns': [{'id': turn['id'], 'original_index': 1, 'text': 'Synthetic original', 'speaker_scoped_id': 'speaker:A'}]}}
        elif path == '/api/forget/preview':
            data = {'expected_state': 'synthetic', 'turns': 1, 'audio_files': [], 'managed_backup_count': 0}
        else:
            data = {'operations': [], 'highlights': [], 'bindings': [], 'revisions': []}
        await route.fulfill(json=data)
    await page.route('**/api/**', route_api)
    await page.goto(BASE + '/c/synthetic')
    row = page.locator('.turn-row').first
    await expect(row.get_by_role('button', name='该片段缺少时间信息，无法定位音频')).to_be_disabled()
    await expect(row.get_by_role('button', name='查看证据')).to_be_visible()
    more = row.locator('details.turn-more')
    await expect(more).to_be_visible()
    summary = more.locator('summary').first
    await summary.focus()
    await summary.press('Enter')
    await expect(more).to_have_attribute('open', '')
    await row.get_by_role('button', name='纠正转写').click()
    draft = row.locator('.correction-field textarea').first
    await draft.fill('Synthetic unsaved correction')
    await summary.click()
    await expect(draft).not_to_be_visible()
    await summary.click()
    await expect(draft).to_have_value('Synthetic unsaved correction')
    await draft.press('Escape')
    await expect(more).not_to_have_attribute('open', '')
    await expect(summary).to_be_focused()
    await summary.press('Space')
    await row.get_by_role('button', name='永久遗忘这句话').click()
    dialog = page.get_by_role('dialog', name='确认永久遗忘')
    await expect(dialog).to_be_visible()
    await dialog.press('Escape')
    await expect(dialog).to_have_count(0)
    await expect(more).to_have_attribute('open', '')
    await expect(draft).to_have_value('Synthetic unsaved correction')
    await page.set_viewport_size({'width': 390, 'height': 844})
    assert await page.evaluate('document.documentElement.scrollWidth <= innerWidth')

async def test_brief_scope_and_labels(page):
    from urllib.parse import parse_qs
    state = {'conversation_error': 0, 'topics_error': False, 'missing_topic': False}
    previews = []
    mutations = []
    async def route_api(route):
        parsed = urlparse(route.request.url)
        path = parsed.path
        if not path.startswith('/api/'):
            return await route.continue_()
        if route.request.method == 'POST':
            mutations.append(path)
        if path == '/api/session':
            data = {'csrf_token': 'synthetic', 'profile': 'fixture'}
        elif path == '/api/conversations':
            data = {'items': ([{'conversation_id': f'conv:{i}', 'title': f'Synthetic conversation {i}'} for i in range(100)] if 'cursor' not in parse_qs(parsed.query) else [{'conversation_id': 'conv:101', 'title': 'Synthetic conversation 101'}, {'conversation_id': 'conv:0', 'title': 'Synthetic conversation 0'}]), 'next_cursor': 'second' if 'cursor' not in parse_qs(parsed.query) else None}
        elif path == '/api/conversations/conv%3Afar' or path == '/api/conversations/conv:far':
            if state['conversation_error']:
                return await route.fulfill(status=state['conversation_error'], json={'error': {'code': 'unavailable', 'message': 'synthetic source unavailable'}})
            data = {'conversation_id': 'conv:far', 'title': 'Far synthetic'}
        elif path == '/api/topics':
            if state['topics_error']:
                return await route.fulfill(status=503, json={'error': {'code': 'unavailable', 'message': 'synthetic topics unavailable'}})
            data = {'topics': [{'id': 'topic:A', 'title': 'Topic A'}] + ([] if state['missing_topic'] else [{'id': 'topic:B', 'title': 'Topic B'}])}
        elif path == '/api/briefs/preview':
            body = route.request.post_data_json
            previews.append(body)
            data = {'snapshot_id': 'snapshot:synthetic', 'scope': body['scope'], 'sections': {'background': [{'id': 'entry', 'text': 'Synthetic unconfirmed claim', 'source_state': 'current', 'assertion_state': 'unverified', 'evidence_ids': ['ev']}], 'previous_discussions': [], 'follow_up_candidates': [], 'changes_conflicts': [], 'unknowns': []}, 'evidence': [{'id': 'ev', 'turn_id': 'turn:synthetic', 'conversation_id': 'conv:far', 'recording_id': 'rec:synthetic', 'text': 'Synthetic evidence', 'source_state': 'current', 'transcript_revision': 'rev:synthetic', 'source_attachment_id': 'att:synthetic', 'topic_ids': [], 'person_ids': [], 'provenance': 'synthetic'}], 'coverage': {'eligible_turns': 1, 'selected_turns': 1, 'selected_notes': 0, 'omitted_turns': 0, 'omitted_notes': 0}, 'gaps': [{'kind': 'empty_section', 'detail': 'background empty'}], 'degraded': False, 'truncated': False}
        else:
            data = {'people': [], 'consolidations': [], 'enabled': False, 'operations': []}
        await route.fulfill(json=data)
    await page.route('**/api/**', route_api)
    await page.goto(BASE + '/brief?scope=conversation&conversation_id=conv%3Afar')
    await expect(page.get_by_label('Far synthetic', exact=True)).to_be_checked()
    await page.get_by_role('button', name='加载更多会话', exact=True).click()
    await expect(page.get_by_label('Synthetic conversation 101', exact=True)).to_be_visible()
    await expect(page.get_by_label('Far synthetic', exact=True)).to_be_checked()
    await page.get_by_label('Synthetic conversation 101', exact=True).check()
    await expect(page.get_by_label('Synthetic conversation 0', exact=True)).to_have_count(1)
    assert not previews
    assert not mutations
    await page.get_by_role('button', name='生成简报预览', exact=True).click()
    await expect(page.locator('.brief-result')).to_contain_text('尚未核实')
    await expect(page.locator('.brief-result')).to_contain_text('来源当前有效')
    assert previews[-1]['scope']['conversation_ids'] == ['conv:far', 'conv:101']
    await page.goto(BASE + '/brief?scope=topic&topic_id=topic%3AA&topic_id=topic%3AB')
    await expect(page.get_by_label('Topic A', exact=True)).to_be_checked()
    await expect(page.get_by_label('Topic B', exact=True)).to_be_checked()
    assert len(previews) == 1
    await page.get_by_role('button', name='生成简报预览', exact=True).click()
    await expect(page.locator('.brief-result')).to_contain_text('尚未核实')
    assert previews[-1]['scope']['topic_ids'] == ['topic:A', 'topic:B']
    for query in ['scope=topic', 'scope=conversation&conversation_id=conv%3Afar&topic_id=topic%3AA', 'scope=topic&scope=topic&topic_id=topic%3AA']:
        await page.goto(BASE + '/brief?' + query)
        await expect(page.get_by_text('简报范围链接无效，请重新选择', exact=True)).to_be_visible()
        await expect(page.get_by_role('button', name='生成简报预览', exact=True)).to_be_disabled()
    assert len(previews) == 2
    state['missing_topic'] = True
    await page.goto(BASE + '/brief?scope=topic&topic_id=topic%3AA&topic_id=topic%3AB')
    await expect(page.locator('form.temporal-form')).to_contain_text('来源不可用')
    await expect(page.get_by_role('button', name='生成简报预览', exact=True)).to_be_disabled()
    state['missing_topic'] = False
    state['topics_error'] = True
    await page.goto(BASE + '/brief?scope=topic&topic_id=topic%3AA&topic_id=topic%3AB')
    await expect(page.get_by_role('button', name='生成简报预览', exact=True)).to_be_disabled()
    await expect(page.get_by_role('button', name='重试读取主题', exact=True)).to_be_visible()
    state['topics_error'] = False
    await page.locator('form.temporal-form').get_by_role('button', name='重试', exact=False).first.click()
    await expect(page.get_by_label('Topic A', exact=True)).to_be_checked()
    await expect(page.get_by_label('Topic B', exact=True)).to_be_checked()
    await expect(page.get_by_role('button', name='生成简报预览', exact=True)).to_be_enabled()
    state['conversation_error'] = 503
    await page.goto(BASE + '/brief?scope=conversation&conversation_id=conv%3Afar')
    await expect(page.get_by_role('button', name='生成简报预览', exact=True)).to_be_disabled()
    await expect(page.get_by_role('button', name='重试读取会话', exact=True)).to_be_visible()
    state['conversation_error'] = 0
    await page.locator('form.temporal-form').get_by_role('button', name='重试', exact=False).first.click()
    await expect(page.get_by_label('Far synthetic', exact=True)).to_be_checked()
    await expect(page.get_by_role('button', name='生成简报预览', exact=True)).to_be_enabled()
    state['conversation_error'] = 403
    await page.goto(BASE + '/brief?scope=conversation&conversation_id=conv%3Afar')
    await expect(page.locator('form.temporal-form')).to_contain_text('来源不可用或无权访问')
    await expect(page.get_by_role('button', name='生成简报预览', exact=True)).to_be_disabled()
    assert len(previews) == 2
    assert mutations == ['/api/briefs/preview', '/api/briefs/preview']
    await page.get_by_label('Synthetic conversation 0', exact=True).check()
    await expect(page.get_by_role('button', name='生成简报预览', exact=True)).to_be_enabled()

async def test_pairing_qr_render_and_clear(page):
    fixture = json.loads((Path(__file__).resolve().parents[1] / 'fixtures/pairing/qr-v1.json').read_text())
    code = fixture['encode_cases'][0]['pairing_input']
    requests = []
    async def route_api(route):
        path = urlparse(route.request.url).path
        if not path.startswith('/api/'):
            return await route.continue_()
        requests.append((route.request.method, path))
        data = {'csrf_token': 'synthetic', 'profile': 'fixture'} if path == '/api/session' else {'mode': 'token'} if path == '/api/auth-info' else capability() if path == '/api/capabilities' else {'items': [], 'topics': [], 'operations': []}
        await route.fulfill(json=data)
    await page.route('**/api/**', route_api)
    await page.goto(BASE + '/settings#pairing')
    panel = page.locator('#pairing')
    await expect(panel.get_by_role('heading', name='手机配对')).to_be_visible()
    server = panel.get_by_label('采集服务地址（HTTPS，不是本页地址）', exact=True)
    pairing = panel.get_by_label('一次性配对码或签发结果JSON', exact=True)
    generate = panel.get_by_role('button', name='生成配对二维码', exact=True)
    await server.fill('https://ingest.example.com')
    await pairing.fill(code)
    await generate.click()
    await expect(panel.locator('svg')).to_be_visible()
    await expect(panel.locator('svg title')).to_have_text('设备配对二维码')
    for width, height in [(390, 844), (1440, 900)]:
        await page.set_viewport_size({'width': width, 'height': height})
        assert await page.evaluate('document.documentElement.scrollWidth <= innerWidth')
        await panel.locator('svg').scroll_into_view_if_needed()
        await page.screenshot(path=str(OUT / f'pairing-{width}.png'))
    await server.fill('http://ingest.example.com')
    await expect(panel.locator('svg')).to_have_count(0)
    await generate.click()
    await expect(panel.get_by_role('alert')).to_contain_text('HTTPS')
    await server.fill('https://ingest.example.com')
    await pairing.fill('invalid')
    await generate.click()
    await expect(panel.get_by_role('alert')).to_contain_text('配对码')
    await pairing.fill(json.dumps({'pairing_code': code, 'expires_at': '2026-01-01T00:00:00Z'}))
    await generate.click()
    await expect(panel.locator('svg')).to_be_visible()
    await expect(panel).to_contain_text('签发端到期时间，以服务端为准')
    assert code not in page.url
    assert code not in await page.evaluate('JSON.stringify([Object.entries(localStorage),Object.entries(sessionStorage)])')
    await panel.get_by_role('button', name='清除', exact=True).click()
    await expect(panel.locator('svg')).to_have_count(0)
    await expect(pairing).to_have_value('')
    await pairing.fill(code)
    await generate.click()
    await page.get_by_role('link', name='录音', exact=True).click()
    await page.get_by_role('link', name='设置', exact=True).click()
    await expect(page.locator('#pairing svg')).to_have_count(0)
    await expect(page.locator('#pairing').get_by_label('一次性配对码或签发结果JSON', exact=True)).to_have_value('')
    assert not any(method != 'GET' or '/v1/' in path for method, path in requests), requests
    await page.locator('#pairing').get_by_label('采集服务地址（HTTPS，不是本页地址）', exact=True).fill('https://ingest.example.com')
    await page.locator('#pairing').get_by_label('一次性配对码或签发结果JSON', exact=True).fill(code)
    await page.locator('#pairing').get_by_role('button', name='生成配对二维码', exact=True).click()
    await expect(page.locator('#pairing svg')).to_be_visible()
    await page.get_by_role('button', name='退出登录', exact=True).click()
    await page.locator('#auth-credential').fill('synthetic-bootstrap')
    await page.get_by_role('button', name='进入', exact=True).click()
    await expect(page.locator('#pairing svg')).to_have_count(0)
    await expect(page.locator('#pairing').get_by_label('一次性配对码或签发结果JSON', exact=True)).to_have_value('')
    assert not any('/v1/' in path or (method != 'GET' and path not in ['/api/logout', '/api/session']) for method, path in requests), requests

async def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--only', default='all')
    args = parser.parse_args()
    OUT.mkdir(parents=True, exist_ok=True)
    results = []
    async with async_playwright() as p:
        options = {'headless': True, 'args': ['--no-sandbox', '--no-proxy-server']}
        if os.environ.get('BROWSER_PATH'):
            options['executable_path'] = os.environ['BROWSER_PATH']
        browser = await p.chromium.launch(**options)
        for name, test in [('homepage', test_homepage), ('setup', test_setup_import_states), ('search', test_search_advanced_state), ('turns', test_turn_more_actions), ('brief', test_brief_scope_and_labels), ('pairing', test_pairing_qr_render_and_clear)]:
            if args.only not in ('all', name):
                continue
            page = await browser.new_page(viewport={'width': 1440, 'height': 900})
            page.set_default_timeout(5000)
            page_errors = []
            page.on('pageerror', lambda error: page_errors.append(str(error)))
            try:
                await test(page)
                assert not page_errors, page_errors
                results.append({'name': name, 'status': 'PASS'})
            except Exception as error:
                results.append({'name': name, 'status': 'FAIL', 'detail': str(error)})
                await page.screenshot(path=str(OUT / (name + '-failure.png')))
            finally:
                await page.close()
        await browser.close()
    (OUT / ('usability-' + args.only + '.json')).write_text(json.dumps(results, ensure_ascii=False, indent=2))
    print(json.dumps(results, ensure_ascii=False, indent=2))
    if any(r['status'] != 'PASS' for r in results):
        raise SystemExit(1)

if __name__ == '__main__':
    asyncio.run(main())
