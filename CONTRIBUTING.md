# 参与 FeatherGate 开发 · Contributing to FeatherGate

欢迎用中文或英文提问、反馈或提交改动。疑似漏洞请先读[安全报告指南](SECURITY.md)。

## 反馈问题或建议功能

- **报告故障**时，写明版本、部署方式、最短复现步骤、预期和实际结果。涉及模型调用时，注明接口、上游协议和是否流式输出。
- **建议功能**时，描述想完成的任务、当前做法的局限和一个可验证的预期结果。
- 示例和截图只用合成数据。请勿上传密钥、会话、真实对话、原始日志、数据库或配置导出文件。

## 提交改动

1. 每次聚焦一个问题。涉及接口、计费或数据格式的改动，请先说明对现有客户端和数据的影响。
2. 按[开发与测试指南](docs/development.md)运行相关检查。用临时数据库和本机模拟上游复现问题，为修复补充回归测试。
3. 修改控制台时请同步中英文文案，重新构建并一并提交 `web/dist`。提交说明中列出改动原因、验证结果和未运行的检查。

## Reporting issues and proposing features

English and Chinese are both welcome. For suspected vulnerabilities, read the [security policy](SECURITY.md) first.

- **Bug reports** should include the version, deployment method, minimal steps, expected behavior and actual result. For model calls, include the endpoint, upstream protocol and streaming mode.
- **Feature requests** should explain the task, where the current workflow falls short and one way to verify success.
- Use synthetic data in examples and screenshots. Omit credentials, sessions, real conversations, raw logs, databases and configuration exports.

## Submitting changes

1. Keep each change focused. For API, billing or data format changes, describe the impact on existing clients and data before implementation.
2. Run the relevant checks in the [development guide](docs/development.md). Use a temporary database and a local mock upstream. Add a regression test for each fix.
3. For console changes, update both languages where applicable, rebuild and include `web/dist`. Explain the motivation, test results and any checks you skipped.
