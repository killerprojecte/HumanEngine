import assert from 'node:assert/strict'
import test from 'node:test'
import { budgetPreset } from '../app/utils/budget-presets.ts'

test('budgetPreset produces deterministic strict and best_effort drafts', () => {
  const strict = budgetPreset('strict_small')
  const estimated = budgetPreset('estimated_small')
  assert.equal(strict.budgetMode, 'strict')
  assert.equal(estimated.budgetMode, 'best_effort')
  assert.equal(strict.budgetDailyUsd, 0.05)
  assert.equal(strict.budgetRealtimeRatio + strict.budgetMaintenanceRatio <= 0.5, true)
})
