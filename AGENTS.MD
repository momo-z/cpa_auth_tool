# Codex Auth 管理工具 - 实施计划

## Context

需要构建一个轻量级工具，自动管理 Codex Auth JSON 文件的配额轮换。当 auth 文件配额使用率过高或被封禁时，自动从备用池中替换，确保工作目录始终有足够可用的 auth 文件。项目需支持 Docker Compose 部署，提供简单的 Web 界面用于配置修改和日志查看。

## 技术栈

- **后端**: Go + Gin（轻量、编译为单二进制）
- **定时任务**: robfig/cron/v3
- **前端**: 纯 HTML/CSS/JS（由 Gin 提供静态文件服务）
- **部署**: Docker Compose

## 项目结构

```
cpa_auth_tool/
├── main.go              # 入口：启动 HTTP 服务 + 定时器
├── config.go            # 配置加载/保存/热更新
├── manager.go           # 核心 auth 轮换逻辑
├── checker.go           # 调用代理 API 检查配额
├── scheduler.go         # cron 定时任务管理
├── handler.go           # HTTP API 路由处理
├── models.go            # 数据结构定义
├── web/                 # 前端静态文件
│   └── index.html       # 单页面（配置 + 日志 + 触发）
├── config.json          # 默认配置文件
├── Dockerfile
├── docker-compose.yml
├── go.mod
└── go.sum
```

## 配置文件 (config.json)

```json
{
  "auth_dir": "/data/auth",
  "backup_dir": "/data/backup",
  "proxy_url": "http://192.168.50.2:8317/v0/management/api-call",
  "proxy_token": "122145",
  "used_percent_threshold": 70,
  "target_auth_count": 5,
  "schedule_cron": "0 * * * *",
  "schedule_enabled": true,
  "port": 8080
}
```

> `used_percent_threshold`：大于此值的 auth 文件将被移至备用目录

## 核心流程（manager.go）

### 轮换流程 `RunRotation()`

> **性能原则**：所有文件逐个遍历处理，不批量加载到内存。每处理完一个文件后再读取下一个。

1. **创建临时目录** `auth_dir/.tmp_rotation/`
2. **获取文件名列表**：仅读取 `auth_dir` 中 `codex_*.json` 的文件名列表（`os.ReadDir`，不读内容）
3. **逐个遍历处理**（每次只读取一个文件内容）：
   - 读取当前文件 JSON → 提取 `access_token` 和 `account_id`
   - 调用代理 API 检查配额
   - 根据结果**立即处理当前文件**：
     - API 返回 **401/403/423** → 重命名为 `banned_codex_xxx.json`，移至 `backup_dir`
     - `used_percent > threshold`（**严格大于**阈值） → 移至临时目录
     - `used_percent <= threshold` → 跳过，计数器 +1
   - 记录本次结果到日志切片
   - 继续下一个文件
4. **补充阶段**：
   - 计算缺口 = `target_auth_count - 当前剩余数`
   - 若缺口 > 0：获取 `backup_dir` 中 `codex_*.json` 文件名列表（跳过 `banned_*`）
   - **逐个遍历**备用文件：读取 → 检查配额 → 若 `used_percent < threshold` 则移入 `auth_dir`
   - 补够数量后**立即停止遍历**，不继续检查剩余备用文件
5. **清理**：将临时目录中的文件逐个移至 `backup_dir`，删除临时目录
6. **记录日志**：写入操作记录到 `logs.json`

## HTTP API（handler.go）

| 方法 | 路径 | 说明 |
|------|------|------|
| GET | `/api/config` | 获取当前配置 |
| PUT | `/api/config` | 更新配置（热更新定时器） |
| POST | `/api/trigger` | 手动触发一次轮换 |
| GET | `/api/logs` | 获取操作日志（最近100条） |
| GET | `/api/status` | 获取工作目录当前 auth 文件列表 |
| GET | `/` | 前端页面 |
