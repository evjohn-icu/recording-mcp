#!/usr/bin/env python3
"""Propose topic links from the worker's bounded curator-input-v1 snapshot."""
import datetime
import json
import math
import os
import sys
import time
import urllib.request

MAX_INPUT_BYTES = 2 * 1024 * 1024
RELATIONS = ('same_topic', 'follow_up', 'contradiction', 'update')
SYSTEM = """你是本地记忆库的记忆策展人。只根据提供的标题、摘要及其真实来源提出关联，绝不新增事实或合并身份。输出严格 JSON：{"proposals":[...]}。
每条字段为 kind（固定 topic_link）、from_topic_id、to_topic_id、relation、reason（非空且最多500字）、evidence_turn_ids（最多100个）、confidence（0到1）。
same_topic表示同一件事的不同表述，contradiction表示说法矛盾，二者无序。follow_up表示直接延续或追问，update表示信息更新，二者from较早、to较晚。
两端必须是不同的已提供topic，至少一端为target。引用只能来自两端已提供证据，且两端都必须有引用。不得编造ID。
有向关系只依据earliest_mentioned_at/latest_mentioned_at：时间未知或范围重叠则不得提出。数组顺序不代表先后。
同一实体、项目或设备在不同会话讨论可提出待人工复核的关系。没有足够证据则不提。输入truncated仅覆盖实际提供内容，不代表全部历史。"""


def require(condition, message):
    if not condition:
        raise ValueError(message)


def timestamp(value):
    if value is None:
        return None
    require(isinstance(value, str), 'invalid timestamp')
    result = datetime.datetime.fromisoformat(value.replace('Z', '+00:00'))
    require(result.tzinfo is not None, 'timestamp requires timezone')
    return result


def first_json_object(text):
    start = text.find('{')
    if start < 0:
        return ''
    depth, in_string, escaped = 0, False, False
    for i in range(start, len(text)):
        char = text[i]
        if escaped:
            escaped = False
        elif char == '\\' and in_string:
            escaped = True
        elif char == '"':
            in_string = not in_string
        elif not in_string:
            if char == '{':
                depth += 1
            elif char == '}':
                depth -= 1
                if depth == 0:
                    return text[start:i + 1]
    return ''


def read_input(conversation, version):
    path = os.environ.get('CONTEXT_CURATE_INPUT')
    require(path, 'CONTEXT_CURATE_INPUT is required')
    with open(path, 'rb') as source:
        raw = source.read(MAX_INPUT_BYTES + 1)
    require(len(raw) <= MAX_INPUT_BYTES, 'curator input exceeds 2 MiB')
    payload = json.loads(raw.decode('utf-8'))
    require(isinstance(payload, dict) and payload.get('version') == 'curator-input-v1', 'unsupported curator input version')
    require(payload.get('conversation_id') == conversation and payload.get('annotation_version') == version, 'curator input target mismatch')
    require(isinstance(payload.get('source_fingerprint'), str) and len(payload['source_fingerprint']) == 64, 'invalid fingerprint')
    require(type(payload.get('truncated')) is bool and isinstance(payload.get('semantic_status'), str), 'invalid metadata')
    topics, target = {}, set()
    for key in ('target_topics', 'other_topics'):
        require(isinstance(payload.get(key), list), 'invalid topics array')
        for topic in payload[key]:
            require(isinstance(topic, dict), 'invalid topic')
            tid = topic.get('id')
            require(isinstance(tid, str) and tid and tid not in topics and isinstance(topic.get('title'), str), 'invalid topic identity')
            for field in ('conversation_ids', 'conversation_titles'):
                require(isinstance(topic.get(field), list) and all(isinstance(v, str) for v in topic[field]), 'invalid conversation metadata')
            for field in ('lexical_rank', 'semantic_rank'):
                require(type(topic.get(field)) is int and topic[field] >= 0, 'invalid branch rank')
            require('earliest_mentioned_at' in topic and 'latest_mentioned_at' in topic, 'missing timestamps')
            timestamp(topic['earliest_mentioned_at'])
            timestamp(topic['latest_mentioned_at'])
            topics[tid] = topic
            if key == 'target_topics':
                target.add(tid)
    by_topic, supplied = {tid: set() for tid in topics}, set()
    for key, cap in (('target_evidence', 200), ('other_evidence', 120)):
        require(isinstance(payload.get(key), list) and len(payload[key]) <= cap, 'invalid evidence array')
        for evidence in payload[key]:
            require(isinstance(evidence, dict), 'invalid evidence row')
            for field in ('source_note_id', 'source_note_version', 'kind', 'summary'):
                require(isinstance(evidence.get(field), str), 'invalid evidence field')
            require(evidence['summary'].strip() and len(evidence['summary']) <= 1000, 'invalid summary')
            ids, tids = evidence.get('evidence_turn_ids'), evidence.get('topic_ids')
            require(isinstance(ids, list) and 0 < len(ids) <= 100 and all(isinstance(v, str) and v for v in ids), 'invalid evidence ids')
            require(isinstance(tids, list) and tids and all(isinstance(tid, str) and tid in topics for tid in tids), 'invalid evidence topics')
            for tid in tids:
                require((tid in target) == (key == 'target_evidence'), 'evidence scope mismatch')
                by_topic[tid].update(ids)
            supplied.update(ids)
    allowed = payload.get('allowed_evidence_turn_ids')
    require(isinstance(allowed, list) and all(isinstance(v, str) for v in allowed) and allowed == sorted(supplied), 'allowed ids must equal supplied evidence')
    return payload, topics, target, by_topic


def validate_proposals(proposals, topics, target, by_topic):
    require(isinstance(proposals, list) and len(proposals) <= 500, 'invalid proposals array')
    kept = []
    for p in proposals:
        require(isinstance(p, dict) and p.get('kind') == 'topic_link', 'invalid proposal kind')
        a, b = p.get('from_topic_id'), p.get('to_topic_id')
        require(isinstance(a, str) and isinstance(b, str) and a in topics and b in topics and a != b, 'invalid endpoints')
        require(a in target or b in target, 'proposal must include target')
        require(p.get('relation') in RELATIONS, 'invalid relation')
        ids = p.get('evidence_turn_ids')
        require(isinstance(ids, list) and 0 < len(ids) <= 100 and all(isinstance(v, str) for v in ids), 'invalid proposal evidence')
        refs = set(ids)
        require(refs <= by_topic[a] | by_topic[b] and refs & by_topic[a] and refs & by_topic[b], 'evidence must cite both supplied endpoints')
        reason, confidence = p.get('reason'), p.get('confidence')
        require(isinstance(reason, str) and reason.strip() and len(reason) <= 500, 'invalid reason')
        require(type(confidence) in (int, float) and math.isfinite(confidence) and 0 <= confidence <= 1, 'invalid confidence')
        if p['relation'] in ('follow_up', 'update'):
            dates = [timestamp(topics[tid][field]) for tid in (a, b) for field in ('earliest_mentioned_at', 'latest_mentioned_at')]
            require(all(value is not None for value in dates) and dates[1] < dates[2], 'directed relation requires comparable timestamps')
        kept.append({key: p[key] for key in ('kind', 'from_topic_id', 'to_topic_id', 'relation', 'reason', 'evidence_turn_ids', 'confidence')})
    return kept


def main():
    conversation = os.environ.get('CONTEXT_CURATE_CONVERSATION', '')
    version = os.environ.get('CONTEXT_CURATE_VERSION', '')
    output_path = os.environ['CONTEXT_PROPOSALS']
    payload, topics, target, by_topic = read_input(conversation, version)
    if not payload['target_evidence'] or not payload['other_topics'] or not payload['other_evidence']:
        proposals = []
    else:
        url = os.environ.get('CURATOR_MODEL_URL', 'https://ark.cn-beijing.volces.com/api/plan/v3/chat/completions')
        model = os.environ.get('CURATOR_MODEL', 'doubao-seed-2.0-mini')
        key = os.environ.get('CURATOR_API_KEY') or os.environ.get('VOLC_API_KEY', '')
        opener = urllib.request.build_opener(urllib.request.ProxyHandler({'https': os.environ.get('HTTPS_PROXY', 'http://172.22.23.201:6152')}))
        body = json.dumps({'model': model, 'messages': [{'role': 'system', 'content': SYSTEM}, {'role': 'user', 'content': json.dumps(payload, ensure_ascii=False)}],
                           'temperature': 0, 'max_tokens': int(os.environ.get('CURATOR_MAX_TOKENS', '2048'))}).encode()
        for attempt in range(4):
            try:
                request = urllib.request.Request(url, data=body, headers={'Authorization': f'Bearer {key}', 'Content-Type': 'application/json'})
                with opener.open(request, timeout=300) as response:
                    result = json.load(response)
                raw = result['choices'][0]['message'].get('content') or ''
                parsed = json.loads(first_json_object(raw))
                require(isinstance(parsed, dict) and 'proposals' in parsed, 'missing proposals')
                proposals = parsed['proposals']
                break
            except Exception:
                if attempt == 3:
                    raise
                time.sleep(3 * (attempt + 1))
        proposals = validate_proposals(proposals, topics, target, by_topic)
    with open(output_path, 'w', encoding='utf-8') as output:
        json.dump({'proposals': proposals}, output, ensure_ascii=False, allow_nan=False)
    print(f'curator: {conversation[:24]} version={version} proposed={len(proposals)}')


if __name__ == '__main__':
    try:
        main()
    except Exception as exc:
        print(f'curator: {exc}', file=sys.stderr)
        sys.exit(1)
