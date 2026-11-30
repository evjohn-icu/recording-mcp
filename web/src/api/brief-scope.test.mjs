import test from 'node:test'
import assert from 'node:assert/strict'
import { briefScopeSeedFromParams, briefScopeLink } from './brief-scope.ts'

const parse = (query) => briefScopeSeedFromParams(new URLSearchParams(query))
const error = '简报范围链接无效，请重新选择'

test('no entry parameters keep the manual conversation picker', () => {
  assert.deepEqual(parse('utm=ignored'), { kind: 'conversation', conversationIds: [], topicIds: [], explicit: false })
})
test('entry IDs trim and deduplicate without splitting identifiers', () => {
  assert.deepEqual(parse('scope=topic&topic_id=%20topic%3AA%20&topic_id=topic%3AA&topic_id=topic%3AB'), { kind: 'topic', conversationIds: [], topicIds: ['topic:A', 'topic:B'], explicit: true })
  assert.deepEqual(parse('scope=conversation&conversation_id=conv%3AA&conversation_id=conv%3AA'), { kind: 'conversation', conversationIds: ['conv:A'], topicIds: [], explicit: true })
})
test('invalid entry links never become an implicit all-library range', () => {
  for (const query of ['scope=topic', 'topic_id=a', 'scope=', 'scope=topic&scope=topic&topic_id=a', 'scope=person&person_id=a', 'scope=topic&topic_id=', 'scope=topic&topic_id=a&topic_id=%20', 'scope=conversation&conversation_id=a&topic_id=b', 'scope=topic&topic_id=a&conversation_id=', 'scope=topic&topic_id=a&person_id=b', 'scope=topic&topic_id=a&project_id=b']) {
    const seed = parse(query)
    assert.equal(seed.explicit, true, query)
    assert.equal(seed.error, error, query)
    assert.deepEqual(seed.conversationIds, [], query)
    assert.deepEqual(seed.topicIds, [], query)
  }
})
test('builders emit repeated encoded IDs and reject empty ranges', () => {
  assert.equal(briefScopeLink('topic', [' topic:A ', 'topic:A', 'topic:B & C']), '/brief?scope=topic&topic_id=topic%3AA&topic_id=topic%3AB+%26+C')
  assert.equal(briefScopeLink('conversation', ['conv:A']), '/brief?scope=conversation&conversation_id=conv%3AA')
  assert.throws(() => briefScopeLink('topic', []))
  assert.throws(() => briefScopeLink('conversation', [' ']))
})
