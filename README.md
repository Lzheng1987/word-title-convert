# word-title-convert · 郑同学-Word 标题自动编号转换工具

一个基于 Go 标准库的单文件 Word 标题编号转换工具：自动识别 `.docx` 文档中的标题级别，剥离手写死的编号文本，替换为 Word 原生自动多级编号，调整章节顺序后编号会自动更新。

适用于 AI 生成的 Word 文档（标题编号常为「1.1」「第一章」「一、」等纯文本），以及从 WPS / Word 导出的带手写编号的文档。

## 功能特性

- **标题级别识别**：通过 `styles.xml` 样式名（`标题 1–9` / `Heading 1–9`）匹配 `pStyle`，并兼容段落大纲级别 `outlineLvl`；针对 WPS 模板中 `styleId` 为纯数字、样式名为 `Normal` 的情况做了防误判处理。
- **手写编号剥离**：识别「第1章 / 第一章 / 1.1 / 1-1 / 1、 / （一） / 一、 / Chapter 1」等多种前缀，兼容全角数字、全角点、全角空格与 NBSP 等 Unicode 空白；支持编号跨多个 `<w:t>` run 分布的情况，逐 run 精确裁剪，保留原有文字格式。
- **自动多级编号**：向 `word/numbering.xml` 新建或合并 9 级 `abstractNum` / `num`（自动避让已有 ID），向标题段落注入符合 OOXML 元素顺序的 `w:numPr`；文档原本无 `numbering.xml` 时自动补齐 `[Content_Types].xml` 与 `document.xml.rels`。
- **三种编号样式**：
  | 预设 | 效果 |
  | --- | --- |
  | `decimal`（默认） | `1` / `1.1` / `1.1.1` |
  | `chapter` | `第1章` / `1.1` / `1.1.1` |
  | `chinese` | `第一章` / `一、` / `（一）` / `1.1.1.1` |
- **拖放式 Web 界面**：前端静态资源通过 `go:embed` 内嵌进可执行文件，无需额外文件；支持点击/拖拽上传、样式切换、转换结果统计与自动下载。
- **零外部依赖**：仅使用 Go 标准库（`archive/zip`、`encoding/xml` 相关字符串与正则处理、`net/http` 等），无需第三方包。

## 技术栈

| 层次 | 实现 |
| --- | --- |
| 后端 | Go 1.21+，标准库 `net/http` + `archive/zip` + `regexp` |
| 文档处理 | 直接读写 OOXML（`.docx` 本质为 ZIP 包），不依赖 Office COM 组件 |
| 前端 | 原生 HTML + CSS + JavaScript，`//go:embed static/index.html` 内嵌 |

## 快速开始

环境要求：Go 1.21 及以上。

```bash
# 构建
go build -o word-title-convert .

# 启动（默认端口 10021）
./word-title-convert

# 指定端口
./word-title-convert 8080
```

Windows 下：

```powershell
go build -o word-title-convert.exe .
.\word-title-convert.exe
```

启动后浏览器访问 `http://localhost:10021`；如指定了端口则访问对应端口。

## HTTP API

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| `GET` | `/` | 转换页面 |
| `POST` | `/api/convert` | 转换 `.docx` 文件 |

`POST /api/convert` 使用 `multipart/form-data`：

| 字段 | 说明 |
| --- | --- |
| `file` | 待转换的 `.docx` 文件（最大 200 MB） |
| `preset` | 编号样式：`decimal`（默认）、`chapter`、`chinese` |

成功响应示例（文件内容以 Base64 返回，前端直接构造下载）：

```json
{
  "ok": true,
  "filename": "文档_自动编号.docx",
  "data": "UEsDB...",
  "stats": { "1": 6, "2": 19, "3": 30, "stripped": 55 }
}
```

失败时返回 `{"error": "错误说明"}`。

## 使用说明

- 仅支持 `.docx` 格式；旧版 `.doc` 请先在 Word 中另存为 `.docx`。
- 识别依据是标题样式（`标题 1–9` / `Heading 1–9`）或段落大纲级别；只要识别为标题，就会删除手写编号前缀并应用自动多级编号。
- 转换后如需自动目录，请在 Word 中删除原手写目录，通过「引用 → 目录 → 自动目录」重新插入。
- 处理在本地服务完成，不调用外部接口，不留存上传文件。

## 项目结构

```
.
├── main.go             # OOXML 解析/转换逻辑与 HTTP 服务
├── go.mod              # Go 模块定义
└── static/
    └── index.html      # 内嵌 Web 页面
```

## 开源协议

[MIT License](LICENSE) © 2026 郑同学
