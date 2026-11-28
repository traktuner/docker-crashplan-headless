import { test } from 'node:test'
import assert from 'node:assert/strict'
import { collapsesToMenu } from '../src/shared/segmented.ts'

const long = ['Schedule & options', 'Files', 'Destinations', 'Exclusions', 'Retention'].map((label) => ({ label }))

test('tab bars never collapse into a menu, so every tab stays visible on phones', () => {
  assert.equal(collapsesToMenu(long, true), false)
})

test('long value choices still collapse into a menu', () => {
  assert.equal(collapsesToMenu(long, false), true)
})

test('short value choices stay buttons', () => {
  assert.equal(collapsesToMenu(['1h', '4h', '1d', 'Off'].map((label) => ({ label })), false), false)
  assert.equal(collapsesToMenu(['First', 'Second', 'Third'].map((label) => ({ label })), false), false)
})
