import assert from 'node:assert/strict';
import test from 'node:test';
import { getCapabilities } from '../src/lib/permissions.ts';

test('getCapabilities matches backend RBAC role matrix', () => {
  const owner = getCapabilities('owner');
  assert.equal(owner.isOwner, true);
  assert.equal(owner.canAuthor, true);
  assert.equal(owner.canOperate, true);
  assert.equal(owner.canApprove, true);
  assert.equal(owner.canInstantiate, true);
  assert.equal(owner.isReaderOnly, false);

  const builder = getCapabilities('builder');
  assert.equal(builder.isOwner, false);
  assert.equal(builder.canAuthor, true);
  assert.equal(builder.canOperate, false);
  assert.equal(builder.canApprove, false);
  assert.equal(builder.canInstantiate, true);
  assert.equal(builder.canValidate, true);

  const operator = getCapabilities('operator');
  assert.equal(operator.canAuthor, false);
  assert.equal(operator.canOperate, true);
  assert.equal(operator.canApprove, false);
  assert.equal(operator.canInstantiate, true);
  assert.equal(operator.canValidate, true);

  const approver = getCapabilities('approver');
  assert.equal(approver.canAuthor, false);
  assert.equal(approver.canOperate, false);
  assert.equal(approver.canApprove, true);
  assert.equal(approver.canInstantiate, false);

  const reader = getCapabilities('reader');
  assert.equal(reader.canAuthor, false);
  assert.equal(reader.canOperate, false);
  assert.equal(reader.canApprove, false);
  assert.equal(reader.canInstantiate, false);
  assert.equal(reader.isReaderOnly, true);
});

