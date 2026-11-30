#!/usr/bin/env python3
"""Cross-session consolidation suite against a real disposable profile stack.

The suite manages its own stack so no route mocks are involved:

1. build a disposable synthetic database (context-eval fixture + audio bridge),
2. adopt it as a fresh temporary profile,
3. start scripts/local-start.sh with consolidation explicitly forced to the
   synthetic generator (GENERATOR/ASR stay off, EMBED/SEMANTIC stay hash;
   synthetic generation requires ALLOW_SYNTHETIC=1),
4. drive the real BriefPage UI in two browser contexts: create ->
   consent-gated generate -> proposed result with source verification -> a
   real note edit hides the stale body -> auto-maintain persists -> the
   worker's automatic scan regenerates -> a second tab causes a genuine
   version conflict,
5. assert the pages recorded zero script errors.

Only newly created temporary profiles and databases are touched.
"""
from __future__ import annotations

import asyncio
import json
import os
import pathlib
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request

from playwright.async_api import async_playwright

ROOT = pathlib.Path(__file__).resolve().parents[1]
ARTIFACTS = pathlib.Path(os.environ.get('BROWSER_ARTIFACT_DIR', '/tmp')) / 'consolidation-suite'
RESULT_PATH = ARTIFACTS / 'consolidation-synthetic-browser.json'
BROWSER_PATH = os.environ.get('BROWSER_PATH')


async def open_consolidations(page):
    summary = page.locator('summary').filter(has_text='跨会话归纳')
    await summary.wait_for(timeout=20000)
    panel = summary.locator('..')
    if await panel.get_attribute('open') is None:
        await summary.click()
    return panel


def free_port() -> int:
    with socket.socket() as sock:
        sock.bind(('127.0.0.1', 0))
        return int(sock.getsockname()[1])


def wait_http(url: str, process: subprocess.Popen, log: pathlib.Path, timeout: float = 60) -> None:
    deadline = time.monotonic() + timeout
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    while time.monotonic() < deadline:
        if process.poll() is not None:
            raise RuntimeError(f'managed stack exited {process.returncode}; see {log}')
        try:
            with opener.open(url, timeout=1) as response:
                if response.status < 500:
                    return
        except (urllib.error.URLError, TimeoutError, OSError):
            time.sleep(0.25)
    raise TimeoutError(f'stack did not become ready at {url}; see {log}')


def stop_process_group(process: subprocess.Popen) -> None:
    if process.poll() is not None:
        return
    try:
        os.killpg(process.pid, signal.SIGTERM)
        process.wait(timeout=15)
    except (ProcessLookupError, subprocess.TimeoutExpired):
        try:
            os.killpg(process.pid, signal.SIGKILL)
        except ProcessLookupError:
            pass
        process.wait()


def prepare_stack() -> tuple[pathlib.Path, str]:
    """Create the disposable database and a fresh profile; return (profiles_root, password)."""
    ARTIFACTS.mkdir(parents=True, exist_ok=True)
    demo_dir = pathlib.Path(tempfile.mkdtemp(prefix='recording-mcp-consolidation-demo.'))
    db = demo_dir / 'synthetic-eval.db'
    audio_dir = demo_dir / 'synthetic-audio'
    audio_dir.mkdir(mode=0o700)
    report = demo_dir / 'context-eval-report.json'
    subprocess.run([str(ROOT / 'bin/context-eval'), '--db', str(db), '--out', str(report)],
                   cwd=ROOT, check=True)
    subprocess.run([sys.executable, str(ROOT / 'scripts/fixture-audio-bridge.py'),
                    '--db', str(db), '--audio-dir', str(audio_dir)], cwd=ROOT, check=True)
    profiles_root = ARTIFACTS / 'profiles'
    shutil.rmtree(profiles_root, ignore_errors=True)
    profiles_root.parent.mkdir(parents=True, exist_ok=True)
    result = subprocess.run([sys.executable, str(ROOT / 'scripts/synthetic-profile-fixture.py'),
                             '--profiles-root', str(profiles_root), '--db', str(db),
                             '--audio-dir', str(audio_dir)], cwd=ROOT, text=True, capture_output=True)
    if result.returncode != 0:
        raise RuntimeError(f'profile fixture failed: {result.stderr.strip()}')
    credentials = json.loads(result.stdout.splitlines()[-1])
    return profiles_root, credentials['alpha_password']


async def login(page, base: str, password: str) -> None:
    await page.goto(base, wait_until='networkidle')
    if await page.locator('#auth-credential').count():
        if await page.locator('#auth-profile').count():
            await page.locator('#auth-profile').select_option('alpha')
        await page.locator('#auth-credential').fill(password)
        await page.get_by_role('button', name='进入').click()
        await page.locator('.profile-toolbar').wait_for(timeout=20000)


async def main() -> int:
    checks: list[dict] = []
    page_errors: list[str] = []

    def record(name: str, ok: bool, detail: str = '') -> None:
        checks.append({'name': name, 'status': 'PASS' if ok else 'FAIL', 'detail': detail})

    profiles_root, password = prepare_stack()
    web_port = free_port()
    # local-start.sh derives the worker health port from the web port unless
    # WORKER_HEALTH_PORT is set; pick one explicitly to avoid collisions.
    health_port = free_port()
    base = f'http://127.0.0.1:{web_port}'
    stack_log = ARTIFACTS / 'local-start.log'
    provider_prefixes = ('GENERATOR_', 'ASR_', 'EMBED_', 'SEMANTIC_', 'CONSOLIDATE_', 'BRIEF_POLISH_', 'WORLDLINE_')
    stack_env = {key: value for key, value in os.environ.items() if not key.startswith(provider_prefixes)}
    # Explicit, self-contained provider selection: the managed stack must never
    # inherit a host-configured real model service.
    stack_env.update({
        'MEMORY_PROFILE_PASSWORD': password,
        'GENERATOR_PROVIDER': 'off',
        'ASR_PROVIDER': 'off',
        'EMBED_PROVIDER': 'hash',
        'SEMANTIC_PROVIDER': 'hash',
        'CONSOLIDATE_PROVIDER': 'synthetic',
        'ALLOW_SYNTHETIC': '1',
        'WORKER_HEALTH_PORT': str(health_port),
    })
    stack = subprocess.Popen(['bash', 'scripts/local-start.sh', 'alpha', str(web_port), str(profiles_root)],
                             cwd=ROOT, env=stack_env, stdout=stack_log.open('w'), stderr=subprocess.STDOUT,
                             start_new_session=True)
    try:
        wait_http(base + '/api/auth-info', stack, stack_log)
        async with async_playwright() as p:
            options = {'headless': True, 'args': ['--no-sandbox', '--no-proxy-server']}
            if BROWSER_PATH:
                options['executable_path'] = BROWSER_PATH
            browser = await p.chromium.launch(**options)
            context_a = await browser.new_context(viewport={'width': 1280, 'height': 1000})
            page_a = await context_a.new_page()
            page_a.on('pageerror', lambda err: page_errors.append(f'A: {err}'))
            context_b = None
            page_b = None
            try:
                await login(page_a, base, password)
                await page_a.goto(base + '/brief', wait_until='networkidle')
                panel = await open_consolidations(page_a)
                record('consolidation-panel-visible', True)

                # The registration pins exactly the first two conversations of
                # the scope form; the API gives their stable titles/ids.
                conversations = await page_a.evaluate("""async () => {
                    const response = await fetch('/api/conversations?limit=100');
                    if (!response.ok) throw new Error('conversations unavailable');
                    const page = await response.json();
                    return (page.items || []).slice(0, 2).map((item) => ({ id: item.conversation_id, title: item.title || item.conversation_id }));
                }""")
                if len(conversations) < 2:
                    raise AssertionError(f'synthetic fixture has {len(conversations)} conversations; need 2')
                checkboxes = page_a.locator('form.temporal-form fieldset').first.locator('input[type="checkbox"]')
                await checkboxes.nth(0).wait_for(timeout=20000)
                await checkboxes.nth(0).check()
                await checkboxes.nth(1).check()

                await panel.get_by_role('button', name='从当前简报范围创建注册').click()
                item = page_a.locator('.consolidation-item').first
                await item.wait_for(timeout=20000)
                await page_a.locator('.consolidation-status-empty').first.wait_for(timeout=20000)
                record('registration-created-from-scope', True, json.dumps(conversations, ensure_ascii=False))

                # Open the detail and confirm generation is consent-gated.
                await item.get_by_role('button').first.click()
                generate = page_a.get_by_role('button', name='生成归纳')
                await generate.wait_for(timeout=20000)
                record('generate-disabled-without-consent', await generate.is_disabled())
                await page_a.get_by_role('checkbox', name='我同意将该注册范围的当前内容发送给服务端配置的模型生成归纳。').check()
                record('generate-enabled-after-consent', await generate.is_enabled())
                await generate.click()
                # The worker may finish between polls, so wait for the final
                # ready state directly; a transient pending badge is optional.
                await page_a.locator('.consolidation-status-ready').first.wait_for(timeout=90000)
                await page_a.locator('.consolidation-result').first.wait_for(timeout=20000)
                record('generation-consent-resets-after-enqueue', await generate.is_disabled())
                result_text = await page_a.locator('.consolidation-result').inner_text()
                model_text = await page_a.locator('.consolidation-detail > .page-subtitle').first.inner_text()
                record('generation-ready-proposed',
                       '待核对建议' in result_text and '合成归纳：' in result_text
                       and 'synthetic-consolidate' in model_text and '覆盖' in result_text,
                       model_text + '\n' + result_text[:200])
                await page_a.screenshot(path=str(ARTIFACTS / 'consolidation-ready.png'), full_page=True)

                # Source verification reuses the deterministic brief preview and
                # expands the cited entries so evidence text stays resolvable.
                await page_a.get_by_role('button', name='核对来源（按注册范围重建简报并展开证据）').first.click()
                brief_result = page_a.locator('.brief-result')
                await brief_result.get_by_role('heading', name='简报预览').wait_for(timeout=20000)
                await page_a.locator('.brief-result blockquote').first.wait_for(timeout=20000)
                quotes = await page_a.locator('.brief-result blockquote').count()
                source_links = await brief_result.get_by_role('link', name='打开完整来源').count()
                record('source-verification-rebuilds-brief', quotes >= 1 and source_links >= 1,
                       f'evidence_quotes={quotes} source_links={source_links}')

                # A real UI note edit changes a registered source; the next read
                # must hide the old body before any maintenance run.
                source = await page_a.evaluate("""async (conversations) => {
                    for (const conversation of conversations) {
                        const response = await fetch('/api/conversations/' + encodeURIComponent(conversation.id));
                        if (!response.ok) throw new Error('source conversation unavailable');
                        const detail = await response.json();
                        const note = (detail.notes || []).find((note) => note.annotation_version && note.evidence_turn_ids?.length);
                        if (note) return {conversation_id: conversation.id, summary: note.summary};
                    }
                    throw new Error('selected synthetic scope has no editable source note');
                }""", conversations)
                await page_a.goto(base + '/c/' + source['conversation_id'], wait_until='networkidle')
                await page_a.get_by_role('tab', name='AI 归纳', exact=True).click()
                editable = page_a.locator('.note-card').filter(has_text=source['summary']).filter(has=page_a.get_by_role('button', name='编辑')).first
                await editable.wait_for(timeout=20000)
                await editable.get_by_role('button', name='编辑').click()
                textarea = page_a.locator('textarea[id^="note-summary-"]')
                await textarea.wait_for(timeout=10000)
                await textarea.fill('浏览器套件改写后的来源摘要（触发归纳失效）')
                await page_a.locator('.note-editor').first.get_by_role('button', name='保存', exact=True).click()
                await textarea.wait_for(state='detached', timeout=20000)

                await page_a.goto(base + '/brief', wait_until='networkidle')
                await open_consolidations(page_a)
                item = page_a.locator('.consolidation-item').first
                await item.get_by_role('button').first.click()
                stale_alert = page_a.get_by_role('alert').filter(has_text='来源已变化，之前的归纳正文已隐藏')
                await stale_alert.first.wait_for(timeout=20000)
                page_text = await page_a.locator('section.brief-page').inner_text()
                record('stale-hides-body-after-source-edit',
                       (await page_a.locator('.consolidation-result').count()) == 0 and '合成归纳：' not in page_text)
                await page_a.screenshot(path=str(ARTIFACTS / 'consolidation-stale.png'), full_page=True)

                # Auto-maintain needs its own consent and must persist across a
                # reload; the worker's scan then regenerates from changed sources.
                await page_a.get_by_role('checkbox', name='我同意对固定范围自动调用模型维护归纳。').check()
                await item.get_by_role('checkbox', name='自动维护', exact=True).click()
                await item.get_by_text('自动维护中').wait_for(timeout=10000)
                record('auto-maintenance-consent-resets', not await page_a.get_by_role('checkbox', name='我同意对固定范围自动调用模型维护归纳。').is_checked())
                await page_a.reload(wait_until='networkidle')
                await open_consolidations(page_a)
                item = page_a.locator('.consolidation-item').first
                await item.get_by_text('自动维护中').wait_for(timeout=20000)
                persisted = await item.get_by_role('checkbox', name='自动维护', exact=True).is_checked()
                record('auto-maintain-toggle-persists', persisted)
                await item.get_by_role('button').first.click()
                await page_a.locator('.consolidation-result').first.wait_for(timeout=90000)
                detail_line = await page_a.locator('.consolidation-detail .page-subtitle').first.inner_text()
                record('auto-maintenance-regenerates', '来源已变化' not in detail_line, detail_line[:160])

                # A second tab acts as another writer: it disables auto first,
                # so page A still submits the previous version and must see the
                # conflict instead of a silent overwrite.
                context_b = await browser.new_context(viewport={'width': 1280, 'height': 1000})
                page_b = await context_b.new_page()
                page_b.on('pageerror', lambda err: page_errors.append(f'B: {err}'))
                await login(page_b, base, password)
                await page_b.goto(base + '/brief', wait_until='networkidle')
                await open_consolidations(page_b)
                item_b = page_b.locator('.consolidation-item').first
                await item_b.get_by_role('button').first.click()
                await item_b.get_by_text('自动维护中').wait_for(timeout=20000)
                await item_b.get_by_role('checkbox', name='自动维护', exact=True).click()
                await page_b.get_by_role('status').filter(has_text='已关闭自动维护').wait_for(timeout=10000)

                await item.get_by_role('checkbox', name='自动维护', exact=True).click()
                conflict_alert = page_a.get_by_role('alert').filter(has_text='注册已更新，请刷新后重试')
                await conflict_alert.first.wait_for(timeout=10000)
                record('concurrent-version-conflict-surfaces', True)
                # Refreshing page A adopts the other tab's state: auto is off
                # there, so the row checkbox must clear without a stale write.
                await item.get_by_role('button', name='刷新状态').click()
                await page_a.locator('.consolidation-status-ready').first.wait_for(timeout=20000)
                await item.get_by_text('自动维护中').wait_for(state='detached', timeout=10000)
                record('refresh-adopts-other-writer-state', not (await item.get_by_role('checkbox', name='自动维护', exact=True).is_checked()))

                async def failed_list(route):
                    await route.fulfill(status=500, json={'error': {'code': 'internal_error', 'message': 'synthetic list failure'}})
                await page_a.route('**/api/consolidations?limit=50', failed_list)
                await page_a.reload(wait_until='networkidle')
                await panel.get_by_role('alert').wait_for()
                record('list-failure-is-not-empty-state', await page_a.get_by_text('还没有注册；在上方确认简报范围后即可创建。').count() == 0)
                await page_a.unroute('**/api/consolidations?limit=50', failed_list)
                await page_a.reload(wait_until='networkidle')
                await open_consolidations(page_a)
                choices = page_a.locator('form.temporal-form fieldset').first.locator('input[type="checkbox"]')
                await choices.nth(0).check()
                await choices.nth(2).check()
                await page_a.get_by_role('button', name='从当前简报范围创建注册').click()
                await page_a.locator('.consolidation-item').nth(1).wait_for()
                registrations = await page_a.evaluate("async () => (await fetch('/api/consolidations').then(r=>r.json())).consolidations")
                ready_id = next(row['id'] for row in registrations if row['status'] == 'ready')
                from urllib.parse import quote
                ready_url = '**/api/consolidations/' + quote(ready_id, safe='')
                started, release, finished = asyncio.Event(), asyncio.Event(), asyncio.Event()
                async def delayed_detail(route):
                    response = await route.fetch()
                    started.set()
                    await release.wait()
                    try:
                        await route.fulfill(response=response)
                    except Exception:
                        pass  # Cancellation is expected when another row is selected.
                    finally:
                        finished.set()
                await page_a.route(ready_url, delayed_detail)
                ready_row = page_a.locator('.consolidation-item').filter(has=page_a.locator('.consolidation-status-ready'))
                empty_row = page_a.locator('.consolidation-item').filter(has=page_a.locator('.consolidation-status-empty'))
                await ready_row.get_by_role('button').first.click()
                await asyncio.wait_for(started.wait(), 10)
                await empty_row.get_by_role('button').first.click()
                await empty_row.locator('.consolidation-detail').wait_for()
                release.set()
                await asyncio.wait_for(finished.wait(), 10)
                record('late-detail-cannot-replace-selected-registration', await empty_row.locator('.consolidation-detail').count() == 1 and await ready_row.locator('.consolidation-detail').count() == 0)
                await page_a.unroute(ready_url, delayed_detail)
            except Exception as exc:  # noqa: BLE001 - report, then fail the suite
                record('browser-run', False, repr(exc))
            finally:
                await context_a.close()
                if context_b is not None:
                    await context_b.close()
                await browser.close()
    finally:
        stop_process_group(stack)

    record('zero-page-errors', not page_errors, '; '.join(page_errors[:5]))
    failed = [check for check in checks if check['status'] != 'PASS']
    RESULT_PATH.parent.mkdir(parents=True, exist_ok=True)
    report = {'checks': checks, 'page_errors': page_errors, 'artifacts': str(ARTIFACTS)}
    RESULT_PATH.write_text(json.dumps(report, ensure_ascii=False, indent=2) + '\n')
    print(json.dumps(report, ensure_ascii=False, indent=2))
    return 1 if failed else 0


if __name__ == '__main__':
    raise SystemExit(asyncio.run(main()))
