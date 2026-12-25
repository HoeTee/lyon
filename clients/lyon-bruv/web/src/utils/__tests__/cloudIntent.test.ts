import { describe, expect, it } from 'vitest';
import { isCloudWorkspaceTool, needsCloudComputer } from '../cloudIntent';

describe('REQ-UI-006 cloud intent', () => {
  it.each([
    '在电脑上用 Python 生成一个包含 5 行示例数据的 CSV 文件', '配置一个机器人', '查日志', '运行脚本',
    '执行命令', '写代码', '安装依赖', '用浏览器打开首页', '修改项目目录中的文件', '读取 /workspace/demo.csv',
    '检查日志', 'run demo.py', 'install pandas', 'Run Python', 'run node server.js', 'execute a bash script', 'create demo.csv', 'configure a bot',
    'read /workspace/demo.csv', 'use Playwright', 'git status', 'clone this repo', 'check the logs',
  ])('detects %s', (text) => expect(needsCloudComputer(text)).toBe(true));

  it.each(['', '你好', '搜索网页', '什么是 Python？', '不要运行脚本', 'What is Git?', 'What is git status?', '解释一下运行原理', 'do not install packages',
    'Tell me a story', 'summarize the conversation', 'What is a cloud computer?'])('skips %s', (text) => {
    expect(needsCloudComputer(text)).toBe(false);
  });

  it.each(['fs_read', 'fs_tree', 'exec', 'exec_pty', 'apply_patch', 'codemode_exec', 'git_status', 'bash', 'shell_run'])(
    'recognizes %s for legacy tool events', (tool) => expect(isCloudWorkspaceTool(tool)).toBe(true),
  );
  it.each(['web_search', 'brain.bot_read_history', 'recall_memory', 'execute_search', ''])('excludes %s', (tool) => {
    expect(isCloudWorkspaceTool(tool)).toBe(false);
  });
});
