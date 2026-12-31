import { afterEach, describe, expect, it, vi } from 'vitest';
import { api } from '../../api/client';
import { resolveProgress } from '../../components/chat/FloatingTaskBar';
import { createEmptyThreadProjection, submitChatTurn, useAppStore } from '../store';

const cloud = { workspace_id: 'ws', user_id: 'u', provisioner: 'test', created_at: '', execution_kind: 'CLOUD', status: 'SLEEPING' };
const store = useAppStore.getState;
const progress = () => resolveProgress(store().threads.chat, 'zh-CN');

afterEach(() => {
  vi.restoreAllMocks();
  store().resetSessionState();
});

describe('REQ-UI-005/006 live progress', () => {
  it.each([
    ['exec', 'CLOUD', '正在执行命令'],
    ['exec', 'LOCAL', '正在执行命令'],
    ['fs_read', undefined, '正在读取文件'],
    ['fs_write', 'LOCAL', '正在写入文件'],
    ['web_search', undefined, '正在搜索网页'],
    ['custom', 'CLOUD', '正在处理…'],
  ])('projects %s with execution_kind %s', (tool_name, execution_kind, label) => {
    store().applyPlane2Durable({ thread_id: 'chat', kind: 'tool.started', seq: 1, payload: { tool_name, execution_kind, args: { query: 'private' } } });
    expect(progress()).toEqual({ label, phase: 'tool' });
  });

  it('uses dots for thinking and approvals', () => {
    const thread = createEmptyThreadProjection('chat');
    expect(resolveProgress(thread, 'en-US')).toMatchObject({ label: 'Mulling it over', phase: 'thinking' });
    thread.activeTurnStatus = 'WAITING';
    expect(resolveProgress(thread, 'zh-CN')).toMatchObject({ label: '等待你确认…', phase: 'waiting' });
  });

  it.each(['SLEEPING', 'OFFLINE'])('pre-warms %s in parallel, limited to the submitting thread', async (status) => {
    let ready!: () => void;
    const wake = vi.spyOn(api, 'wakeCloudComputer').mockImplementation(() => new Promise(resolve => {
      ready = () => resolve({ ...cloud, status: 'RUNNING' });
    }));
    const send = vi.spyOn(api, 'submitTurn').mockResolvedValue({ turn_id: 't', thread_id: 'chat', status: 'QUEUED', cursor: 1 });
    store().setWorkspaces([{ ...cloud, status }]);
    store().hydrateThreadHistory('other', [], 0);
    store().setDrawerOpen(true, 'library');
    expect(wake).not.toHaveBeenCalled();
    await submitChatTurn('chat', { text: '运行脚本' });
    expect(send).toHaveBeenCalledWith('chat', { text: '运行脚本', requestId: expect.any(String), executionHint: 'CLOUD' });
    expect(wake).toHaveBeenCalledTimes(1);
    expect(store().threads.other.cloudWaking).toBeFalsy();
    expect(progress()).toEqual({ label: '正在唤醒云端电脑…', phase: 'cloud' });
    ready();
    await Promise.resolve();
    expect(store().workspaces[0].status).toBe('RUNNING');
    expect(progress().label).toBe('正在云端电脑准备环境…');
    store().applyPlane2Durable({ thread_id: 'chat', kind: 'tool.started', seq: 1, payload: { tool_name: 'exec', execution_kind: 'LOCAL' } });
    expect(progress().phase).toBe('tool');
  });

  it('keeps the submitted turn active if pre-warming fails', async () => {
    vi.spyOn(api, 'wakeCloudComputer').mockRejectedValue(new Error('offline'));
    vi.spyOn(api, 'submitTurn').mockResolvedValue({ turn_id: 't', thread_id: 'chat', status: 'QUEUED', cursor: 1 });
    store().setWorkspaces([cloud]);
    await submitChatTurn('chat', { text: 'run python' });
    expect(store().threads.chat.activeTurnStatus).toBe('QUEUED');
    expect(progress()).toEqual({ label: '正在思考…', phase: 'thinking' });
  });

  it('does not resurrect progress on a late workspace update after cancellation', async () => {
    vi.spyOn(api, 'submitTurn').mockResolvedValue({ turn_id: 't', thread_id: 'chat', status: 'QUEUED', cursor: 1 });
    store().setWorkspaces([{ ...cloud, status: 'CREATING' }]);
    await submitChatTurn('chat', { text: 'run python' });
    expect(store().threads.chat.cloudWaking).toBe(true);
    store().applyPlane2Durable({ thread_id: 'chat', kind: 'turn.cancelled', seq: 1, payload: {} });
    store().setWorkspaces([{ ...cloud, status: 'RUNNING' }]);
    expect(store().threads.chat.cloudWaking).toBe(false);
    expect(progress().phase).toBe('thinking');
  });

  it('skips pre-warm for chat, another session, local and awake computers', async () => {
    const wake = vi.spyOn(api, 'wakeCloudComputer').mockResolvedValue(cloud);
    vi.spyOn(api, 'submitTurn').mockResolvedValue({ turn_id: 't', thread_id: 'chat', status: 'QUEUED', cursor: 1 });
    store().setWorkspaces([cloud]);
    await submitChatTurn('chat', { text: '你好' });
    store().setWorkspaces([{ ...cloud, session_id: 'other' }, { ...cloud, execution_kind: 'LOCAL' }, { ...cloud, status: 'RUNNING' }]);
    await submitChatTurn('other', { text: '运行脚本' });
    expect(wake).not.toHaveBeenCalled();
  });
});
