// Only submitted instructions are candidates for pre-warming. Actual routing belongs to the server.
const instructions = [
  /在(?:你的|云端)?电脑上|用浏览器|用\s*(?:python|node|bash|shell|playwright)|运行|执行(?:命令|脚本|代码)|写代码|查(?:看)?日志|安装/i,
  /(?:生成|创建|新建|读取|打开|修改|编辑|写入|保存|删除|列出|查看|检查|查找|配置|部署|启动|使用|操作).{0,50}(?:文件|目录|工作区|\/workspace\/|仓库|机器人|服务|浏览器|脚本|日志|playwright|\.csv|\.py|\.txt)/i,
  /\b(?:run|execute|install|deploy|compile|debug|use|launch|start|open|automate)\b.{0,50}\b(?:python3?|node(?:\.js)?|bash|shell|scripts?|commands?|code|tests?|playwright|browser|server|service|packages?|npm|pnpm|pip)\b/i,
  /\b(?:create|generate|save|write|read|edit|modify|open|list|check|inspect|delete|configure|set up|clone)\b.{0,60}(?:\b(?:files?|directories|directory|folders?|logs?|bots?|repos?|repositories|repository|services?|workspace|code|scripts?)\b|\/[\w.-]+\/|\.(?:csv|py|js|json|txt|md)\b)/i,
  /\b(?:run|execute)\s+(?:[\w.-]+\.(?:sh|py|js)|ls|pwd|pytest|make|docker)\b|\binstall\s+[\w@-]+/i,
  /\bon (?:your |the |my )?(?:cloud )?computer\b|\bgit\s+(?:status|diff|log|clone|pull|push|checkout|commit|add|branch|fetch)\b|\b(?:npm|pnpm|pip) (?:install|run)\b/i,
];

export function needsCloudComputer(text: string): boolean {
  if (/^(?:什么是|解释一下|介绍一下|what (?:is|are)\b|explain\b)/i.test(text.trim())) return false;
  if (/不要(?:运行|执行|安装|唤醒)|\b(?:don't|do not) (?:run|execute|install|wake)\b/i.test(text)) return false;
  return instructions.some((pattern) => pattern.test(text));
}

export function isCloudWorkspaceTool(toolName: string): boolean {
  return /^(?:(?:fs|git|shell)_.+|exec|exec_pty|apply_patch|codemode_exec|bash|shell)$/i.test(toolName);
}
