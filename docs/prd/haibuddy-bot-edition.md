# Fairy × HaiBuddy（Bot 形态测试版）产品需求文档（PRD v1.0）

- **目标分支**：`feat/haibuddy`（基于 `main` 长期演进，默认对接公司 Beta 环境 `beta-apisix.hgj.com`）
- **覆盖客户端**：`macos/`（Swift 6 原生 `FairyMac`）+ `ios/`（Swift 6 原生 `FairyApp`），共源 `FairyCore`（不改动即将退役的旧 MyGo `desktop/`）
- **关联上游服务与库**：`whale-user-center`、`whale-nas-manager-server`、`hai-buddy-biz`、`hai-buddy-capability-host`、`tool-hub`、HaiBuddy Beta MySQL（只读账号直连专家 Skill 与 MCP 绑定表）
- **当前状态**：正式定稿（2026-12-31 Owner 拍板通过；文档已归档，待 Owner 通知后启动实施）

---

## 1. 产品定位与核心决策基线

### 1.1 立项背景
Fairy 主线（`main`）服务于个人助理场景；`feat/haibuddy` 分支在此基础上完整接入公司海管家 **HaiBuddy** 项目的企业身份体系、Whale NAS 文件与知识库体系、专家商业开通（Entitlement）与全局专家 Skill 体系，以及行业标准 `MCP Apps (ui://)` 交互卡片协议，在纯原生 macOS 与 iOS 客户端上真实检验国际物流高频业务在 **Bot 持续对话形态** 下的产品体验。

### 1.2 已锁定的 7 项核心产品与架构边界
1. **登录与多企业隔离**：仅接入**海管家 Web SSO 跳转授权登录**（不做原生短信验证码表单），按 `1 个 Fairy 用户 UUID = 1 个 HaiBuddy ownerKey (enterpriseId:userId)` 联邦映射，支持侧边栏一键热切换企业，天然实现跨企业 100% 物理数据隔离。
2. **全 Bot 共享专家 Skill + 严守商业开通门禁**：不把专家固化成孤立预置 Bot；用户自由创建/使用任意 Bot，**所有 Bot 均可按需调用当前空间已开通的全部海管家专家 Skill 与 MCP 工具**，未开通专家严格拦截并引导开通。
3. **客户端内 100% 原生闭环专家开通全流程**：不跳外部网页，在 `FairyMac` 与 `FairyApp` 内完整实现专家市场浏览、服务确认（`SERVICE`）、电子主合同沿用/签署与业务协议勾选（`CONTRACT`）、动态规则配置（`RULES`）、资质/样本上传与 AI 制单子服务/自定义单证申请（`MATERIAL` + `applications`）、驳回重提（`REAPPLY`）、已开通修订（`REVISE`）及港前推送配置。
4. **测试期只读直连 Beta MySQL 读取专家 Skill 与绑定关系**：`server/internal/haibuddy/` 通过最小权限只读 MySQL 连接池直连 Beta 库读取专家/系统包 MCP 绑定与 `buddy_agent_pi_skills`，并内置 `INFORMATION_SCHEMA` 双模自适应探测，无缝兼容 Beta 当前库结构与 `hb-073`（`V151–V154`）技能重构升库前后的平滑切换。
5. **双轨通用卡片协议（下沉 `main`，客户端 0 私有 `CardV1` 代码）**：采用 **「Fairy 纯原生 SwiftUI 轻量卡片 + MCP 官方标准 `MCP Apps (ui://)` 沙箱卡片」** 双轨标准并直接合入 `main`；存量能力包输出的旧 `CardV1 (sdui.v1)` 由 `feat/haibuddy` 服务端薄兼容桥透明转译为原生摘要卡或内置单文件 `ui://haibuddy-compat/sdui-v1.html` 标准 MCP App。
6. **客户端范围**：仅覆盖全新 Swift 6 原生 **`macos/`** 与 **`ios/`** 双端，不触碰旧 MyGo 桌面端。
7. **防分叉分支架构**：通用底座合入 `main`；海管家专属逻辑 100% 物理隔离在 `server/internal/haibuddy/`（独立 `hb_0001_*.sql` 迁移命名空间，绝不占用 `main` 的 `0030+` 迁移顺序号）与独立 Swift 扩展文件中，保障每周 `git merge origin/main` 接近零冲突。

---

## 2. 总体集成架构图

```mermaid
flowchart LR
    subgraph Clients["Fairy 原生双端 (macOS Swift 6 / iOS Swift 6)"]
        SSOUI["海管家 Web SSO 登录 + 侧边栏企业热切换"]
        OnboardUI["原生专家市场 & 完整分步开通向导<br/>(SERVICE / CONTRACT / RULES / MATERIAL / REAPPLY / REVISE)"]
        ChatUI["任意 Bot 持续对话 + 原生 UIBlocks + 标准 MCPAppCardView (WKWebView 沙箱)"]
    end

    subgraph FairyServer["Fairy Server (feat/haibuddy)"]
        Core["Fairy Core (UUID JWT / Thread / Memory / StorageRouter / 通用 MCP Apps 网关)"]
        subgraph HBPkg["独占隔离模块 server/internal/haibuddy/ (hb_0001+ 独立迁移)"]
            AuthBr["SSO 换票 & 企业切换<br/>ownerKey <-> Fairy UUID<br/>AES-256-GCM 托管 access-token"]
            OnboardProxy["专家目录 & 原生入职代理<br/>/v1/haibuddy/experts/*<br/>严格按 Step 白名单透传"]
            SkillRO["Beta MySQL 只读目录源 (Pre/Post HB-073 双模自动探测)<br/>+ All-Bots 专家动态激活器 (access-token & x-hb-* 注入)"]
            NASBr["Whale NAS 双向文件桥<br/>上传验 SHA-256 / Int64 雪花 fileId<br/>format: hb-file 懒替换 & 3 跳剥离 Token 回拉"]
            CardBr["存量 CardV1 服务端兼容桥<br/>简卡 -> summary_card<br/>复杂表单卡 -> ui://haibuddy-compat/sdui-v1.html"]
        end
        Core --- HBPkg
    end

    subgraph HBInfra["公司 Beta / 生产基础设施 (零改动复用)"]
        WUC["whale-user-center<br/>SSO / get-user-info / 切企业"]
        Biz["hai-buddy-biz (:8082)<br/>GET /api/experts 权威开通态<br/>POST /onboarding & /applications"]
        MySQLRO[("HaiBuddy Beta MySQL (只读 SELECT)<br/>expert/system_mcp_binding<br/>buddy_agent_pi_skills")]
        WNAS["whale-nas-manager-server<br/>(Tencent COS)"]
        CapHost["hai-buddy-capability-host (:8093)<br/>& ToolHub MCP Gateway"]
    end

    SSOUI -->|ASWebAuthenticationSession -> fairy://| AuthBr --> WUC
    OnboardUI --> OnboardProxy --> Biz
    OnboardProxy --> NASBr
    ChatUI <--> Core
    SkillRO -->|权威 executable 裁决| Biz
    SkillRO -->|transaction_read_only=1| MySQLRO
    SkillRO -->|Bearer + access-token + x-hb-*| CapHost
    NASBr <--> WNAS
```

---

## 3. 模块一：用户认证与多企业物理隔离（Web SSO）

### 3.1 登录能力探测与 Web SSO 流程
1. **免登录配置探测（通用钩子，合入 `main`）**：
   - `GET /v1/auth/config`：个人版返回 `auth_mode: "password"`；当 `HAIBUDDY_ENABLED=true` 时返回 `{ "auth_mode": "haibuddy_sso", "sso_login_url": "<WHALE_SSO_URL>", "callback_scheme": "fairy" }`。
2. **双端客户端登录交互（`FairyMac` & `FairyApp`）**：
   - 探测到 `haibuddy_sso` 时，隐藏个人版邮箱密码、注册与重置口令表单，呈现黑曜石品牌图标与 **「使用海管家账号登录（Sign in with HaiBuddy）」** 主按钮（支持中英双语切换）；
   - 点击拉起 `ASWebAuthenticationSession` 打开统一 Web SSO 页（携带 `redirect_url=fairy://haibuddy-auth/callback`），登录成功后回调拿到 `token=<whale_access_token>`；
   - 客户端调用 `POST /v1/auth/haibuddy/exchange` 换取标准 Fairy `AuthResponse`（Access JWT + Refresh Token）直进主对话界面（`#if DEBUG` 构建保留隐藏的测试 Token 粘贴入口）。
3. **服务端权威验票与 `ownerKey` 物理隔离**：
   - 严禁信任客户端自报用户信息或无签名的网关 `whale-identity` 头；服务端直调 `GET {WHALE_BASE_URL}/whale-user-center/whale/user/get-user-info?source=public-head` 获取权威 `(userId, enterpriseId, enterpriseName, nickName, phone)`；
   - 计算 `ownerKey = enterpriseId > 0 ? "${enterpriseId}:${userId}" : "personal:${userId}"`；
   - 在独立表 `haibuddy_user_bindings` 中建立 **`1 个 ownerKey ↔ 1 个独立 Fairy users.id (UUID)`** 映射（自动建号置 `status='active'` 免人工审核），并以 AES-256-GCM 加密存储 `whale access-token`——**零改动现有 29 张业务表即实现不同企业与个人空间之间 Bot、会话、记忆、附件、提醒的 100% 物理隔离**。

### 3.2 侧边栏企业热切换与 Token 过期自愈
- macOS 左栏底栏与 iOS 左侧抽屉底栏账号区双行显示 **「用户昵称 + 当前企业名称（或个人空间）」**；
- 点击企业名称弹出已授权企业选择器（`GET /v1/haibuddy/enterprises` → `user-enterprise-auth-list`），选择后调 `POST /v1/haibuddy/enterprises/switch`（服务端调 `switch-enterprise` + 重验 `get-user-info` → 签发目标 `ownerKey` 对应的 Fairy JWT），客户端 1 秒内热重置本地账本切入新企业工作台，无需重新走 SSO；
- 运行期若上游 `access-token` 返回 401 / `500040000`，服务端返回专用错误码 `ERR_HAIBUDDY_TOKEN_EXPIRED`，客户端顶部轻横幅提示一键重走 `ASWebAuthenticationSession` 续期，不丢失当前输入草稿。

---

## 4. 模块二：全 Bot 共享专家 Skill 体系 & Beta MySQL 双模只读直连

### 4.1 全 Bot 共享专家心智与两阶段按需加载
1. **所有 Bot 皆可调用所有已开通专家**：
   - 用户自由使用默认 `Fairy` 或按客户/航线创建自定义 Bot（右侧 Bot 设置提供 `允许调用海管家专家能力` 开关，默认开启）；同一对话内可跨知识库、单证、舱单、港前、邮件、工作流等多个已开通专家无缝串联。
2. **阶段一 · L1 专家开通态目录轻注入（Once-Block）**：
   - 每轮按当前 `ownerKey` 读取 `hai-buddy-biz GET /api/experts`（30s 短缓存，开通状态变更时主动失效），向 TurnContext 注入 `<haibuddy_experts>`（区分 `subscribed` 已开通可执行专家、`unsubscribed` 未开通在线专家，以及系统 `DEFERRED` 工具包摘要），空会话不塞入底层工具 Schema。
3. **阶段二 · L2 动态激活（MCP 工具 + `SKILL.md` 同步注入）**：
   - **`haibuddy_activate_expert(expert_codes, pack_codes?, tool_query?)`**：
     - **权限硬裁决**：以 `hai-buddy-biz GET /api/experts` 的 `executable == true` 为**唯一权限真值**（严禁仅凭 MySQL 表存在记录就放行！）；
     - **已开通**：激活对应专家绑定的 MCP 工具（`≤15` 工具一步全载，`>15` 工具配合 Fairy `tool_search` 精选加载，单调只增保 1h KV Cache），并在工具回执中**同步返回该专家 `auto_load = 1` 的 `EXPERT` `SKILL.md` 完整业务规程正文**与 `auto_load = 0` 的子技能目录；
     - **未开通**：拒绝加载任何工具，返回 `unavailable_code` / `unavailable_reason` 并自动向消息流挂载一张原生 **「专家开通引导卡」**（点击卡片上的 **`立即开通`** 直接在客户端内拉起第 5 章原生专家入职向导弹窗！）。
   - **`haibuddy_read_expert_skill(target_code, skill_key, file_path?)`**：
     - 二次校验 `target_code` 已开通后，按需读取 `auto_load = 0` 细分 SOP（如舱单改单/暂缓删单/异常催办规程）或 `files_json` 中的参考文件。

### 4.2 Beta MySQL 只读直连与 Pre/Post HB-073 双模自适应契约
经核查，HaiBuddy 已在 `V110` 废弃 `buddy_back_mcp_connection`（改为直接端点绑定），且当前 Beta 库尚未合入 `hb-073`（`V151–V154`）技能绑定表。因此 `server/internal/haibuddy/` 内置 `HaiBuddyExpertCatalogProvider` 接口与 `BetaMySQLCatalogProvider` 实现，遵守以下硬规范：

1. **连接池安全双保险**：
   - 仅在 `server/internal/haibuddy/` 引入纯 Go MySQL 驱动，连接初始化强制执行 `SET SESSION transaction_read_only = 1; SET SESSION max_execution_time = 2000;`，最大连接数 `<= 10`，配合 `5–15s` 内存缓存与 `(binding_revision, skill_version)` 水位指纹；
   - Beta MySQL 账号遵循最小表级 `GRANT SELECT`：仅授权 `buddy_back_expert_mcp_binding`、`buddy_back_system_mcp_binding`、`buddy_agent_pi_skills`、`buddy_back_expert_skill_binding`、`buddy_back_system_pack_skill_binding`（**严禁授权**含密文凭证的 `buddy_back_user_mcp_binding` 及订阅隐私表）。
2. **`INFORMATION_SCHEMA` 双模自动切换（Beta 升库当天零发版无缝过渡）**：
   - 启动及每 60s 探测一次 `buddy_back_expert_skill_binding`、`buddy_back_system_pack_skill_binding` 与 `buddy_back_system_mcp_binding.load_mode` 是否存在：
     - **Post-HB-073 模式**（表/列已就绪）：从 `buddy_back_expert_skill_binding` / `buddy_back_system_pack_skill_binding` `INNER JOIN buddy_agent_pi_skills`（过滤 `enabled=1 AND scope='EXPERT' AND status='ENABLED'`）读取 `auto_load=1/0` 的 `SKILL.md` 正文、`files_json` 与 `requires_json`；
     - **Pre-HB-073 过渡模式**（Beta 升库前）：自动回退读取 `buddy_back_expert_mcp_binding` / `buddy_back_system_mcp_binding` 上的 `prompt_name`（调 MCP `prompts/get`）与 `fallback_guidance_md` 兜底指导。
3. **`token_ref` 安全解析**：
   - MySQL 绑定表仅存 `token_ref` 引用名，Fairy 服务端通过环境变量映射表 `HAIBUDDY_GATEWAY_TOKENS_JSON`（`token_ref -> ToolHub Bearer Token`）在内存中解析鉴权头，数据库零明文密钥。

---

## 5. 模块三：客户端内 100% 原生专家市场与完整入职开通向导（`FairyMac` & `FairyApp`）

在 `FairyMac` 与 `FairyApp` 的「连接 / 能力」面板首屏提供 **「海管家专家（Experts）」** 专区，同时支持从聊天流中的「未开通专家引导卡」一键直达对应专家的原生开通向导，**全程在客户端内原生完成，零外部网页跳转**。

### 5.1 专家目录与详情页（7 态矩阵 + 3 类业务特例）
1. **分组目录与 7 种权威展示态**（服务端代理 `GET /v1/haibuddy/experts` → `hai-buddy-biz GET /api/experts`）：
   - 按 `expertType`（订舱 / AI 制单 / 单证舱单 / 查询跟踪 / 其他）分组展示专家头像（从 Whale NAS 代理并本地缓存）、名称、副标题与状态胶囊：
     - `NOT_ONBOARDED`（未开通）：主按钮 **「邀请入职并开通服务」**（若 `openingIdentity` 与当前企业/个人空间不符，按钮置灰并提示一键切换空间）；
     - `ONBOARDING`（开通中）：顶部展示 **6 步开通审核进度条**（前 4 步已完成、第 5 步“后台配置开通”进行中、第 6 步待就绪）；
     - `REVIEW_REJECTED`（审核未通过）：顶部红/琥珀提示条「入职审核未通过 · **查看原因**」（弹窗展示 `finalReview.reviewedAt` 与 `comment`），主按钮 **「重新申请」**；
     - `ACTIVE`（已开通）：主按钮 **「去对话中使用」**（填入 `quickCommandText` 或切回当前 Bot）；
     - `SUSPENDED`（已暂停）/ `OFFLINE`（已下线）/ `NOT_RELEASED`（即将上线）：只读说明态。
   - *注*：后端内部字段 `app_open_enabled` 与 `proxy_register_enabled` 属运营审批后台副作用，客户端无需任何外跳分支。
2. **三类专家专属原生扩展（完整保留）**：
   - **特例 A · AI 制单专家（`product_general_ai_tools`，仅企业空间）**：在详情页内按子服务卡片独立展示与逐项申请开通——包含**预设单证子服务**（宁波舱单、金达指令核对、提单确认件、危险品申报单 `dgForm`、保函 `Indemnity` 等）与**「+ 申请企业自定义制单专家（`CUSTOM`）」**，并支持对已创建的自定义制单服务执行删除（`DELETE /v1/haibuddy/experts/ai-document-services?serviceId=...`）；
   - **特例 B · 港区数据专家（`product_port_data`）**：`executable == true` 时在详情页提供原生 **「推送配置」** 子面板；
   - **特例 C · 已开通单证/舱单类专家（`expertType == "DOCUMENT"` 且非 `AUTO_ALL`）**：提供 **「查看开通流程」** 只读历史回看（支持按轮次切换 `applicationHistory`），并在 `canRevise / canResumeRevision` 时支持发起线上零中断 **「修改配置（`REVISE`）」**。

### 5.2 客户端原生分步开通向导状态机（共享 `ExpertOnboardingStore`）
将入职状态机、按 Step 严格拆分的无多余字段 `Encodable` 请求体（严格遵守 `ExpertOnboardingService` 的 `request.keySet()` 白名单校验，杜绝多传 `null` 字段触发 `400 INVALID_ONBOARDING`）及 `409` 乐观锁自动重拉对账引擎下沉至共享 Swift 层，macOS（Sheet 向导）与 iOS（Navigation 推栈向导）共用同一套严谨逻辑：

1. **Step 1 · `SERVICE`（服务确认与草稿初始化）**：
   - 先调 `GET /onboarding` 检查已有草稿进度；新发起时 `POST /onboarding { step: "SERVICE", expectedVersion: 0 [, requestedService] }` 生成 `applicationId`；
   - 若同空间已有生效同版主合同（`canSkipContract == true`）且该产品无额外业务协议，服务端自动标记 `contract.inherited = true` 并直接跳至 `RULES` 或 `MATERIAL`。
2. **Step 2 · `CONTRACT`（主服务合同 + 4 产品专属业务用户协议）**：
   - **主服务合同**：纯文本电子协议展示 + 勾选框 + 回传 `contractDigest`（无需手写签名画板）；
   - **业务用户协议（`businessAgreements`）**：完整支持上海舱单（`product_cangdan`）、青岛舱单（`product_qd_cangdan`，与上海舱单互享已同步豁免）、AFR（`product_afr`）、VGM（`product_vgm`）挂载的专属业务服务协议弹窗阅读与勾选（回传 `businessAgreementDigests` + `enforceBusinessAgreements: true`）；
   - **主合同沿用混合态**：当 `contract.inherited == true` 但存在 `businessAgreements` 时，主合同折叠为「服务合同已沿用（免重签）· 查看合同」提示条，用户仅需勾选业务用户协议即可下一步。
3. **Step 3 · `RULES`（动态开通规则表单引擎）**：
   - 仅当 `detail.rules.items` 非空时展示；原生渲染全部 **5 种控件形态**：`select`（单选 Picker）、`checks`（多选复选组）、`number`（`1..999` 正整数输入）、`input`（`<=200` 字无控制字符单行输入）、`text`（只读说明条，全只读时按钮显示「确认已知悉」）；
   - 实时计算 `visibleWhen` 条件显隐（`code=v1,v2` / `code!=v1,v2`），**且提交 `selections` 时强制为被隐藏项自动回填其 `defaultValue`**（满足后端 `selections.size() == rules.size()` 硬校验）；`DOCUMENT` 类专家在最终提交前支持从 `MATERIAL` 切回 `RULES` 修改。
4. **Step 4 · `MATERIAL`（资质/样本上传 + 本地 SHA-256 + 两阶段原子提交）**：
   - **客户端前置校验与上传**：限制文件数 `<= 10`、**总大小 `<= 10 MiB`**、单文件名 `<= 100` 字符、14 类白名单扩展名（`doc/docx/pdf/xls/xlsx/et/xml/txt/png/jpg/jpeg/rtf/eml/zip`）；使用 Swift `CryptoKit.SHA256` 计算 64 位小写哈希后经服务端代理上传至 Whale NAS（`type="manifest"`，**使用 `Int64/String` 兼容解码器无损解析 64 位雪花 `fileId` 防精度丢失**）；
   - **完整支持 3 种资料表单模式**：
     1. 普通 `MANUAL` 专家：可选上传附件（允许空数组 `[]`）；
     2. 预设 AI 制单子服务：支持填写 `documentRequirements`（`<=4000` 字）及文件角色标记（源文件 vs 目标模板 `targetFileIds`，其中危险品 `product_ai_dgForm` 强制校验至少 1 个源文件 + 1 个目标文件）；
     3. 自定义 AI 制单（`CUSTOM`）：必填单证类型名 `typeName`（`1..128` 字）、制单要求 `requirements` 及严格互斥且全覆盖的「源单据样本 `sourceFileIds` + 目标单据模板 `targetFileIds`」；
   - **两阶段原子提交**：① 先 `GET /onboarding` 复核版本鲜度 → ② `POST /onboarding { step: "MATERIAL", expectedVersion, files, ... }` 拿到 `saved.version` → ③ `POST /applications { applicationAcknowledged: true, applicationId, expectedVersion: saved.version, files: saved.files }`（精确 4 键），提交成功后立即刷新专家目录缓存。
5. **驳回重提（`REAPPLY`）、无中断修订（`REVISE`）与 409 冲突自愈**：
   - `REAPPLY` 自动保留已签主合同免重签，直接进入 `RULES` / `MATERIAL`；
   - `REVISE` 编辑草稿期间不影响线上已开通 `ACTIVE` 专家的正常对话调用，未做任何改动提交时友好提示 `规则和资料没有变更`；
   - 遇到 `APPLICATION_VERSION_CHANGED`、`CONTRACT_CHANGED`、`FILE_CHANGED` 等 409/校验错误码时，自动重拉 `GET /onboarding` 对账刷新 UI（`CUSTOM_DOCUMENT_TASK_PENDING/UNKNOWN` 严禁自动重试并提示联系管理员）。

---

## 6. 模块四：文件与知识库体系（Whale NAS 双向旁路桥接）

不改动 Fairy `attachments` 表约束与 `StorageRouter`（完整保留本地/S3 缩略图与 `attachment_read` 扫描件 PDF 多模态视觉阅读体验），通过独立表 `haibuddy_attachment_refs` 双向打通 **Whale NAS（腾讯 COS）**：

1. **上行（聊天附件 → `format: "hb-file"` 无感懒上传）**：
   - 用户照常在客户端发送 PDF/Excel/图片进入 Fairy；当模型调用参数 Schema 含 `format: "hb-file"` 的海管家工具并传入当前用户的 Fairy `attachment_id` 时，`HaiBuddyMCPBridge` 校验归属后先查 `haibuddy_attachment_refs` 缓存（命中 0ms 复用），未命中则流式上传至 `whale-nas-manager-server`（无损解析 64 位 `fileId`）落库并透明替换参数。
2. **下行（海管家单证 / 沙箱产物 → 3 跳剥离 Token 安全回拉）**：
   - 下游返回 Whale NAS `fileId` 或业务订单文件时，服务端携带用户 `access-token` 请求 `{nasReadBaseUrl}/{fileId}`（或 `hai-buddy-biz /api/files/read`），**在跟随 `301/302` 重定向至白名单 COS 下载地址时强制限制 `<=3` 跳并剥离 `access-token` 头**，写入当前用户 Fairy 附件库后直接在双端呈现原生文件预览与另存卡片。
3. **企业知识库直连**：
   - 挂载 `/mcp/knowledge`（`knowledge_search` / `knowledge_read`，Milvus 2.5+ 混合检索，仅需服务端 `X-Service-Token`），全空间所有 Bot 默认可用。

---

## 7. 模块五：双轨通用交互卡片协议（下沉 `main` + 存量 `CardV1` 服务端兼容）

1. **轨道一 · Fairy 纯原生 SwiftUI 卡片**：`chart`、`widget`（`metrics` / `comparison` / `summary_card` / `checklist`）、`todo`、`question`、`approval` 保持 0 WebView 纯原生极速渲染。
2. **轨道二 · 行业标准 `MCP Apps (io.modelcontextprotocol/ui)`（直接合入 `main`）**：
   - `UIBlockDTO` 新增 `type: "mcp_app"`（`UIMCPAppSpec`）与原地更新事件 `SSEEventUIBlockUpdated`（按 `block_id / card_key` 持久化更新并多端同步）；
   - 服务端新增通用网关 `GET /v1/mcp-apps/resource`（拉取 `ui://...` HTML、合并 `_meta.ui.csp`、支持 `ETag/304`）与 `POST /v1/mcp-apps/tools/call`（代理 `visibility: ["app"]` UI 工具调用，破坏性写操作触发客户端原生系统确认框）；
   - `FairyMac` 与 `FairyApp` 共源实现 `MCPAppCardView`（`WKWebView` 隔离自定义 Scheme `fairy-mcp-app://sandbox/`、默认 `connect-src 'none'` 零 Token 暴露、JSON-RPC 2.0 `2026-01-26` `postMessage` 桥、实时注入 Fairy 黑白灰浅/深主题 CSS 变量与语言、内联禁滚自适应高度 `120–560pt` + 右上角「全屏展开」Sheet + 远端历史卡片轻量占位回收防内存膨胀）。
3. **存量 `CardV1 (sdui.v1)` 零客户端私有代码兼容桥（隔离在 `server/internal/haibuddy/`）**：
   - 纯只读简卡自动转为原生 `summary_card`；
   - 含 `form` / `table` / `attachment_list` / `call_ui_tool` 的复杂交互卡（如 `cangdan` 7 种舱单草稿与发送路由卡）由服务端包装为标准 `mcp_app` 块，指向后端内嵌的 ~30KB 单文件通用模板 `ui://haibuddy-compat/sdui-v1.html`（服务端自动补齐私有 `cardContext` 与用户 `access-token`）。

---

## 8. 分支隔离结构与三阶段实施路线图

### 8.1 上游 `main` vs `feat/haibuddy` 隔离边界
- **先合入 `main`（100% 通用能力，零海管家耦合）**：
  1. `GET /v1/auth/config` 登录模式发现接口、`auth.Service.IssueSessionForUser` 与 `app.go` 模块挂载钩子；
  2. 标准 **`MCP Apps (ui://)`** 协议、`server/internal/mcpapps/` 网关及 `macos/` + `ios/` 双端 `MCPAppCardView` 沙箱宿主。
- **`feat/haibuddy` 分支独占（与 `main` 日常开发零文件冲突）**：
  1. `server/internal/haibuddy/`：独立 `HAIBUDDY_*` 配置、独立迁移目录 `hb_0001_*.sql`（写入独立 `haibuddy_schema_migrations` 表，**绝不触碰 `server/migrations/0030+`**）、Web SSO 与切企业、专家目录与入职全流程代理、Beta MySQL 双模只读 `CatalogProvider`、每轮动态 `access-token` & `x-hb-*` MCP 客户端、Whale NAS 双向文件桥、`sdui-compat` 单文件模板与异步事件 Webhook；
  2. 客户端独立 Swift 文件：`FairyAPIClient+HaiBuddy.swift`、`HaiBuddySSOView.swift`、`HaiBuddyEnterpriseSwitcher.swift`、`HaiBuddyExpertsMarketView.swift`、`HaiBuddyExpertOnboardingWizard.swift`（含共享 `ExpertOnboardingStore`）。

### 8.2 分阶段交付计划
- **Phase 0（通用 `MCP Apps` 底座 + SSO 多企业 + Beta MySQL 只读双模技能与知识库/ToolHub 首通）**：
  - `main` 落地通用扩展钩子与双端 `MCPAppCardView`（用 `ToolHub` 现有 `ui://` MCP App 验证闭环）；
  - 切出 `feat/haibuddy` 分支：打通海管家 Web SSO 登录、`ownerKey ↔ Fairy UUID` 多企业热切换、Beta MySQL 双模只读直连（Pre/Post HB-073 自适应）、全 Bot 按需激活已开通专家 Skill/工具、企业知识库 `/mcp/knowledge` 与 `ToolHub` 接入。
- **Phase 1（客户端内完整原生专家开通向导 + Whale NAS 双向文件桥 + 舱单/单证业务全闭环）**：
  - 双端落地「海管家专家」市场与完整分步原生开通向导（`SERVICE / CONTRACT / RULES / MATERIAL / REAPPLY / REVISE` + AI 制单子服务/自定义单证 + 港前推送配置 + 对话内未开通卡片一键唤起向导）；
  - 落地 Whale NAS `format: "hb-file"` 无感懒上传与单证文件安全回拉预览；
  - 落地 `sdui-compat` 兼容桥，端到端跑通舱单申报、提单单证、港前货踪、邮件与工作流全闭环。
- **Phase 2（异步事实事件主动回推与体验深化）**：
  - 开放 `/v1/haibuddy/internal/expert-events` 对接 RocketMQ 事实桥（单证回执/货踪异常自动更新卡片、推入 Bot 时间线并触发桌面/APNs 通知）。

---

## 9. 端到端核心验收标准（10 条 AC）

1. **AC-01（Web SSO 与多企业 100% 物理隔离）**：macOS/iOS 自动切换海管家 Web SSO 登录并经 `whale-user-center/get-user-info` 权威验票；侧边栏 1 秒热切换企业/个人空间，不同 `ownerKey` 下的 Bot、对话、记忆、附件 100% 隔离。
2. **AC-02（全 Bot 共享已开通专家 Skill & Beta MySQL 双模自适应）**：默认助手与任意自定义 Bot 均可按需激活当前空间 `executable == true` 的专家 MCP 工具与 `SKILL.md` 规程；MySQL 只读连接强制 `transaction_read_only=1`，且在 Beta 升库 `hb-073`（`V151–V154`）前后均无需改代码自动适配。
3. **AC-03（未开通硬门禁与一键唤起客户端开通向导）**：在任意 Bot 请求未开通专家时，100% 拦截底层工具加载，并在消息流展示原生开通引导卡，点击「立即开通」直接在客户端内打开该专家的原生入职向导。
4. **AC-04（客户端原生入职：主合同沿用与 4 产品专属业务协议）**：原生向导准确处理 `canSkipContract` 免重签主合同，同时完整支持上海舱单、青岛舱单（含互免逻辑）、AFR、VGM 的 `businessAgreements` 阅读勾选与 `digest` 校验。
5. **AC-05（客户端原生入职：5 类动态规则与隐藏项 `defaultValue` 保真）**：原生渲染 `select/checks/number/input/text` 与 `visibleWhen` 联动显隐，被隐藏规则项提交时 100% 自动携带 `defaultValue` 通过后端全键校验。
6. **AC-06（客户端原生入职：NAS 资料 SHA-256 校验与 AI 制单双角色/自定义申请）**：严格执行 `<=10` 文件、总计 `<=10 MiB`、文件名 `<=100` 字及本地 SHA-256 校验，无损解码 64 位雪花 `fileId`，完整跑通普通专家、AI 制单预设子服务（含 `dgForm` 双角色）与 `CUSTOM` 自定义制单的两阶段原子提交，以及 `REVIEW_REJECTED -> REAPPLY`（免重签主合同）与 `ACTIVE -> REVISE`（线上零中断修订）。
7. **AC-07（Whale NAS `hb-file` 双向流转与重定向剥离 Token）**：聊天附件调 `format: "hb-file"` 工具自动懒上传并缓存 `fileId`；下游 NAS/单证文件回拉严格遵守 `<=3` 跳白名单 COS 重定向且剥离 `access-token`，在双端原生预览。
8. **AC-08（标准 `MCP Apps ui://` 沙箱宿主与主题融合）**：双端 `MCPAppCardView` 通过 `fairy-mcp-app://sandbox/` 与 `connect-src 'none'` 强隔离渲染 `ToolHub` 及海管家 `ui://` 卡片，支持自适应高度、全屏展开、浅/深双主题与中英联动、破坏性工具原生二次确认及 `ui_block_updated` 状态持久化。
9. **AC-09（存量 `CardV1` 零客户端私有代码闭环）**：舱单申报等存量 `sdui.v1` 工具经服务端 `card_bridge` 转为原生 `summary_card` 或 `ui://haibuddy-compat/sdui-v1.html` 完整跑通填表与提交。
10. **AC-10（低冲突同步 `main`）**：`feat/haibuddy` 零新增 `server/migrations/0030+` 文件；`HAIBUDDY_ENABLED=false` 时个人版全量测试 100% 零回归；合并 `origin/main` 无结构性冲突。

---

## 技术契约附录（Appendices）

> 本附录浓缩自 HaiBuddy 后端/前端/数据库源码全量只读审计结果，使本仓库 PRD 100% 自包含，实施阶段可直接按附录契约编写服务端代理、MySQL 只读查询与 Swift 6 客户端 DTO。

---

### 附录 A：客户端原生入职向导接口与按 Step 严格字段白名单

#### A.1 专家目录、入职与子服务接口映射

| Fairy 服务端代理端点 | 透传上游（`hai-buddy-biz`） | 关键入参 / 响应说明 |
| --- | --- | --- |
| `GET /v1/haibuddy/experts` | `GET /hai-buddy-biz/api/experts` | 返回 `experts[]`（含 `code`, `name`, `expertType`, `avatarFileId`, `serviceDescription`, `serviceSteps`, `detailContent`, `quickCommandText`, `openingIdentity`, `openingMode`, `releaseStatus`, `onboardingStatus`, `activationStatus`, `status`, `executable`, `unavailableCode`, `unavailableReason`, `canSkipContract`, `onboardingStage`, `onboardingSteps`；AI 制单另含 `documentPresetServiceCodes`, `documentApplicationStatuses`, `documentServices`, `customDocumentExperts`）。*注：`app_open_enabled` / `proxy_register_enabled` 仅后台审批副作用，不上报客户端。* |
| `GET /v1/haibuddy/experts/{code}/onboarding` | `GET /hai-buddy-biz/api/experts/{code}/onboarding` | Query 可选 `requestedService`、`applicationId`；返回 `IExpertOnboardingDetail`（含乐观锁 `version`、`applicationId`、`stage`、`contract`、`contractStatus`、`businessAgreements`、`rules`、`rulesConfirmation`、`files`、`material`、`canSkipContract`、`canRevise`、`canResumeRevision`、`applicationHistory`、`finalReview`）。 |
| `POST /v1/haibuddy/experts/{code}/onboarding` | `POST /hai-buddy-biz/api/experts/{code}/onboarding` | 按 Step 保存或推进状态；**上游强校验 `request.keySet()` 精确白名单，多传任何未知键或 `null` 键均返 `400 INVALID_ONBOARDING`**。 |
| `POST /v1/haibuddy/experts/{code}/applications` | `POST /hai-buddy-biz/api/experts/{code}/applications` | 最终提交入职申请；**上游仅接受精确 4 键**：`{ "applicationAcknowledged": true, "applicationId": "...", "expectedVersion": 4, "files": [...] }`。 |
| `DELETE /v1/haibuddy/experts/ai-document-services` | `DELETE /hai-buddy-biz/api/experts/ai-document-services?serviceId=...` | 删除已创建的 AI 制单业务服务卡片。 |

#### A.2 `POST /api/experts/{code}/onboarding` 按 Step 精确 JSON 键名白名单

上游 `ExpertOnboardingService.java` 允许的顶层全集严格限定为 13 个键：
`step`, `expectedVersion`, `applicationId`, `contractDigest`, `businessAgreementDigests`, `enforceBusinessAgreements`, `ruleDigest`, `selections`, `files`, `customDocument`, `documentRequirements`, `targetFileIds`, `requestedService`。

客户端（Swift `Encodable`）与服务端代理均须**按 Step 拆分为独立结构体，仅编码该 Step 允许的非空键**：

| `step` | 必填键 | 条件可选键 | 业务约束与校验红线 |
| --- | --- | --- | --- |
| `SERVICE` | `step`, `expectedVersion` | `requestedService`（仅 `product_general_ai_tools` 传预设 `serviceCode` 或 `"CUSTOM"`） | 若命中 `canSkipContract == true` 且无需 `businessAgreements`，服务端自动填充 `contract.inherited = true` 并直接跳过 `CONTRACT` 至 `RULES`/`MATERIAL`。 |
| `CONTRACT` | `step`, `expectedVersion`, `contractDigest` | `businessAgreementDigests`, `enforceBusinessAgreements`（仅 `detail.businessAgreements` 非空时传，后者传 `true`）, `requestedService`, `applicationId` | 主合同为纯文本电子协议（企业 `2026.09` / 个人 `2026.10-personal`），无手写签名；`contractDigest = SHA-256(version + "\n" + content)`。非 `CONTRACT` 步严禁携带 `businessAgreementDigests`。 |
| `RULES` | `step`, `expectedVersion`, `ruleDigest`, `selections` | `requestedService`, `applicationId` | 5 种 `presentation`：`select`（必须在 `options` 内）、`checks`（非空子集 `string[]`）、`number`（`^[1-9]\d{0,2}$`）、`input`（非空白、`<=200` 字、无 ISO 控制字符）、`text`（只读，回传 `defaultValue`）。**`visibleWhen`（`code=v1,v2` / `code!=v1,v2`）隐藏的规则仍必须在 `selections` 中回填其 `defaultValue`**，否则触发 `INVALID_RULE_SELECTION`。 |
| `MATERIAL` | `step`, `expectedVersion`, `files` | `targetFileIds`（预设 AI 制单角色标记）, `documentRequirements`（非 `CUSTOM` 且非空，`<=4000` 字）, `customDocument`（仅 `CUSTOM` 必传）, `requestedService`, `applicationId` | `files` 每项 `{ fileId, fileName, mediaType, size, sha256 }`：`<=10` 个、单文件 `1B..10MiB`、**总大小 `<=10MiB`**、文件名 `<=100` 字符、扩展名白名单 `doc\|docx\|pdf\|xls\|xlsx\|et\|xml\|txt\|png\|jpg\|jpeg\|rtf\|eml\|zip`；普通 `MANUAL` 允许 `files: []`；`product_ai_dgForm` 强制 `0 < targetFileIds.length < files.length`；`CUSTOM` 必传 `customDocument: { typeName (1..128), requirements (0..4000), sourceFileIds (非空), targetFileIds (非空) }` 且源/目标互斥并集覆盖 100% `files`。保存成功后立即连调 `POST /applications`。 |
| `REAPPLY` | `step`, `expectedVersion`, `applicationId` | `requestedService` | 仅 `REVIEW_REJECTED` 可调；归档旧轮入 `applicationHistory`，保留已签 `serviceConfirmation` 与 `contract`（免重签），清空 `files`，退回 `RULES` 或 `MATERIAL`。 |
| `REVISE` | `step`, `expectedVersion`, `applicationId` | 无 | 仅 `expertType == "DOCUMENT"` 且 `ONLINE + ACTIVE + ENABLED` 可调；开启修订草稿（写 `baseApplicationId`），**保持订阅 `ACTIVE` 不中断线上对话**；未改动合同/规则/资料任一项时提交报 `ONBOARDING_REVISION_UNCHANGED`。 |

#### A.3 4 产品专属业务用户协议（`businessAgreements`）映射表

| `product_code` | 协议编码 `code` | 协议标题 `title` | 版本 `version` | 豁免与同步说明 |
| --- | --- | --- | :---: | --- |
| `product_cangdan` | `product_cangdan_service_agreement` | 上海港舱单数据发送服务协议 | `2026.12` | 与 `product_qd_cangdan` 互为 sibling：同企业若一方已 `ACTIVE + ENABLED` 且 `upstreamAgreement.status == "SYNCED"`，另一方自动豁免。 |
| `product_qd_cangdan` | `product_qd_cangdan_service_agreement` | “海管家-数据发送平台”线上服务协议 | `2026.12` | 同上（沪青互免）。 |
| `product_afr` | `product_afr_service_agreement` | AFR发送服务开通协议 | `2026.12` | 需上游业务用户 Token 同步（服务端透传用户 `access-token`）。 |
| `product_vgm` | `product_vgm_service_agreement` | VGM数据发送服务协议 | `2026.12` | 同上。 |

- **摘要算法**：`digest = lower_hex(SHA-256(code + "\n" + version + "\n" + content))`。
- **混合态判定**：当 `contract.inherited == true` 且 `businessAgreements.length > 0` 时，`stage` 仍停留 `CONTRACT`，客户端默认折叠主合同为「服务合同已沿用（免重签）· 查看合同」提示条，要求用户阅读并勾选全部 `businessAgreements`。

#### A.4 `409` 与校验错误码客户端自愈动作表

| 错误码 / HTTP 状态 | 触发原因 | 客户端标准自愈动作 |
| --- | --- | --- |
| `APPLICATION_VERSION_CHANGED` / `MATERIAL_VERSION_CHANGED` / `ONBOARDING_STEP_CHANGED` / `EXPERT_STATE_CHANGED` | 多端并发修改或后台变更进度（`409`） | 自动重新 `GET /onboarding` 合并最新 `version` 与 `stage`，刷新 UI 并 Toast 提示核对。 |
| `CONTRACT_CHANGED` | 主合同版本升级 | 重拉 `GET /onboarding`，清空主合同勾选状态并展示新版合同正文。 |
| `BUSINESS_AGREEMENT_REQUIRED` / `BUSINESS_AGREEMENT_CHANGED` | 未勾选业务协议或协议摘要变更 | 重拉 `GET /onboarding`，重置业务协议勾选框并提示重新阅读确认。 |
| `RULES_CHANGED` / `RULE_CONFIRMATION_REQUIRED` / `INVALID_RULE_SELECTION` | 规则项配置变化或缺失隐藏项默认值 | 重拉 `GET /onboarding`，重新按规则 Schema 初始化 `selections`（补齐隐藏项 `defaultValue`）。 |
| `FILE_CHANGED` / `FILE_FORBIDDEN` / `INVALID_ATTACHMENTS` | NAS 字节/SHA-256 校验失败、文件无权限或超限 | 高亮标红失败文件行，提示移除后重新上传。 |
| `ONBOARDING_REVISION_UNCHANGED` | `REVISE` 未修改合同/规则/资料任一项 | 停留在当前页提示“规则和资料没有变更，无需重新提交”。 |
| `CUSTOM_DOCUMENT_TASK_PENDING` / `CUSTOM_DOCUMENT_TASK_UNKNOWN` | AI 制单直通上游结果未知 | **严禁自动重试提交**，提示“受理结果待核实，请联系管理员确认，不要重复提交”。 |
| `CUSTOM_DOCUMENT_TASK_AUTH_FAILED` / `CUSTOM_DOCUMENT_TASK_REJECTED` | AI 制单网关鉴权失败或上游拒收 | 展示原样原因，引导联系管理员或修改资料后重新发起。 |
| `EXPERT_IDENTITY_NOT_SUPPORTED` / `EXPERT_AUTO_OPENED` / `PRODUCT_NOT_RELEASED` / `PRODUCT_OFFLINE` | 身份不符、自动开通或产品发布态变化 | 刷新 `GET /v1/haibuddy/experts` 目录状态并引导切企业/直接使用。 |
| HTTP `401` / 业务码 `500040000` / `ERR_HAIBUDDY_TOKEN_EXPIRED` | 上游 `access-token` 失效 | 保留当前草稿上下文，顶部横幅引导一键重走 `ASWebAuthenticationSession` 续期。 |

---

### 附录 B：Beta MySQL 只读直连最小权限 DDL 与 Pre/Post HB-073 双模 SQL 契约

> **架构前提**：`buddy_back_mcp_connection` 已于 `V110` 彻底删除，MCP 端点直接保存在绑定表 `endpoint_url` / `display_name` / `token_ref` 中；当前 `feature/beta` 库停在 `V152 (hb074)`，尚未合入 `feature/hb-073-skill-refactor`（`V151–V154`）。

#### B.1 Beta 只读账号最小权限 `GRANT SELECT` 与禁授红线

```sql
-- 1. 仅授予必要 5 张配置与技能表只读权限（后两张表待 HB-073 V152/V153 上线后生效）
GRANT SELECT ON `<haibuddy_beta_db>`.`buddy_back_expert_mcp_binding`         TO 'fairy_haibuddy_ro'@'<allowed_cidr>';
GRANT SELECT ON `<haibuddy_beta_db>`.`buddy_back_system_mcp_binding`         TO 'fairy_haibuddy_ro'@'<allowed_cidr>';
GRANT SELECT ON `<haibuddy_beta_db>`.`buddy_agent_pi_skills`                 TO 'fairy_haibuddy_ro'@'<allowed_cidr>';
GRANT SELECT ON `<haibuddy_beta_db>`.`buddy_back_expert_skill_binding`       TO 'fairy_haibuddy_ro'@'<allowed_cidr>';
GRANT SELECT ON `<haibuddy_beta_db>`.`buddy_back_system_pack_skill_binding`  TO 'fairy_haibuddy_ro'@'<allowed_cidr>';

-- 2. 可选：仅目录元信息列级只读（严禁据此做权限裁决，权限裁决唯一真值为 hai-buddy-biz GET /api/experts）
GRANT SELECT (id, product_code, name, expert_type, release_status, opening_mode, opening_identity)
  ON `<haibuddy_beta_db>`.`buddy_biz_product` TO 'fairy_haibuddy_ro'@'<allowed_cidr>';

-- 3. 资源与连接数上限防护
ALTER USER 'fairy_haibuddy_ro'@'<allowed_cidr>'
  WITH MAX_USER_CONNECTIONS 10
       MAX_QUERIES_PER_HOUR 36000;
```

- **绝对禁授红线表**：
  - 严禁授予 `buddy_back_user_mcp_binding`（含 `auth_token_ciphertext` 与 `oauth_config_json` 密文凭证）；
  - 严禁授予 `buddy_biz_product_subscription`、`buddy_biz_document_application`、`buddy_agent_runs`、`buddy_agent_user` 等业务隐私与会话日志表。
- **连接池会话初始化强制命令**：每条新建物理连接建立后立即执行：
  ```sql
  SET SESSION transaction_read_only = 1;
  SET SESSION max_execution_time = 2000;
  ```
- **缓存与密钥策略**：短 TTL 内存缓存（5–15s，记录 `(binding_revision, skill_version)` 水位指纹）；`token_ref` 仅在内存中通过 `HAIBUDDY_GATEWAY_TOKENS_JSON` 映射为 ToolHub `Bearer Token`，库中零明文密钥。

#### B.2 `INFORMATION_SCHEMA` 双模能力探测 SQL（启动及每 60s 执行）

```sql
SELECT table_name, column_name
FROM information_schema.columns
WHERE table_schema = DATABASE()
  AND (
    (table_name = 'buddy_back_expert_skill_binding' AND column_name = 'skill_id')
    OR (table_name = 'buddy_back_system_pack_skill_binding' AND column_name = 'skill_id')
    OR (table_name = 'buddy_back_system_mcp_binding' AND column_name IN ('pack_code', 'load_mode', 'catalog_summary'))
    OR (table_name = 'buddy_agent_pi_skills' AND column_name = 'requires_json')
  );
```

依据查询结果计算 4 个能力标志：`hasExpertSkillBinding`、`hasSystemPackSkillBinding`、`hasDeferredSystemPacks`、`hasSkillRequiresJson`。

#### B.3 精确只读查询 SQL 契约

1. **专家 → MCP 端点绑定（Pre/Post HB-073 通用；入参 `expert_code` 必须先通过 `executable == true` 门禁）**：
   ```sql
   SELECT b.id AS binding_id, b.expert_code, b.endpoint_url, b.display_name, b.token_ref,
          b.prompt_name, b.fallback_guidance_md, b.revision AS binding_revision, b.update_time
   FROM buddy_back_expert_mcp_binding b
   WHERE b.enabled = 1
     AND b.endpoint_url <> ''
     AND b.expert_code IN (?, ?, ...)
   ORDER BY b.expert_code ASC, b.endpoint_url ASC, b.id ASC;
   ```

2. **系统 MCP 绑定（双模兼容）**：
   - **Pre-HB-073（`hasDeferredSystemPacks == false`）**：
     ```sql
     SELECT b.id AS binding_id, b.endpoint_url, b.display_name, b.token_ref,
            b.prompt_name, b.fallback_guidance_md, b.revision AS binding_revision
     FROM buddy_back_system_mcp_binding b
     WHERE b.enabled = 1 AND b.endpoint_url <> ''
     ORDER BY b.endpoint_url ASC, b.id ASC;
     ```
   - **Post-HB-073（`hasDeferredSystemPacks == true`）**：
     - 轻量 `DEFERRED` 目录（供首轮 L1 路由摘要）：
       ```sql
       SELECT b.pack_code, b.display_name, b.catalog_summary, b.revision AS binding_revision
       FROM buddy_back_system_mcp_binding b
       WHERE b.enabled = 1 AND b.endpoint_url <> ''
         AND b.load_mode = 'DEFERRED' AND b.pack_code IS NOT NULL AND b.pack_code <> ''
       ORDER BY b.pack_code ASC, b.id ASC;
       ```
     - 加载全部 `EAGER` + 已激活的 `DEFERRED` `pack_code`：
       ```sql
       SELECT b.id AS binding_id, b.endpoint_url, b.display_name, b.token_ref,
              b.load_mode, b.pack_code, b.catalog_summary,
              b.prompt_name, b.fallback_guidance_md, b.revision AS binding_revision
       FROM buddy_back_system_mcp_binding b
       WHERE b.enabled = 1 AND b.endpoint_url <> ''
         AND (b.load_mode IS NULL OR b.load_mode = 'EAGER'
              OR (b.load_mode = 'DEFERRED' AND b.pack_code IN (?, ...)))
       ORDER BY b.endpoint_url ASC, b.id ASC;
       ```

3. **专家 → 官方 `EXPERT` 技能（Post-HB-073；Pre-HB-073 或无绑定行时自动回退 MCP `prompts/get(prompt_name)` → `fallback_guidance_md`）**：
   ```sql
   SELECT b.id AS binding_id, b.expert_code, b.auto_load, b.sort_order, b.revision AS binding_revision,
          s.id AS skill_id, s.skill_key, s.name, s.description, s.content,
          s.files_json, s.requires_json, s.version AS skill_version, s.update_time
   FROM buddy_back_expert_skill_binding b
   INNER JOIN buddy_agent_pi_skills s ON s.id = b.skill_id
   WHERE b.enabled = 1
     AND b.expert_code IN (?, ?, ...)
     AND s.scope = 'EXPERT'
     AND s.status = 'ENABLED'
   ORDER BY b.expert_code ASC, b.sort_order ASC, b.id ASC;
   ```
   *(按需 L2 读单条子技能时追加 `AND b.skill_id = ? LIMIT 1`，并始终带入已鉴权的 `b.expert_code IN (...)`)*

4. **系统 `DEFERRED` 工具包 → 官方 `EXPERT` 技能（Post-HB-073）**：
   ```sql
   SELECT b.id AS binding_id, b.pack_code, b.auto_load, b.sort_order, b.revision AS binding_revision,
          s.id AS skill_id, s.skill_key, s.name, s.description, s.content,
          s.files_json, s.requires_json, s.version AS skill_version, s.update_time
   FROM buddy_back_system_pack_skill_binding b
   INNER JOIN buddy_agent_pi_skills s ON s.id = b.skill_id
   WHERE b.enabled = 1
     AND b.pack_code IN (?, ...)
     AND s.scope = 'EXPERT'
     AND s.status = 'ENABLED'
   ORDER BY b.pack_code ASC, b.sort_order ASC, b.id ASC;
   ```

5. **`V154` 官方种子技能验数清单（共 9 条）**：
   - Pack `sys_email` → `official-pack-sys-email` (`auto_load=1, sort=10`)；Pack `sys_account_billing` → `official-pack-sys-account-billing` (`auto_load=1, sort=10`)；
   - `product_port_data` → `official-expert-port-data` (`auto_load=1, sort=10`)；`product_general_ai_tools` → `official-expert-ai-documents` (`auto_load=1, sort=10`)；
   - 10 舱单/VGM 专家共享主干 → `official-cangdan-core-workflow` (`auto_load=1, sort=10`) 与改单异常 SOP → `official-cangdan-modify-issues-exceptions` (**`auto_load=0, sort=30`**)；
   - 专项规程（`auto_load=1, sort=20`）：沪青国内舱单 `official-cangdan-domestic-rules`、VGM `official-cangdan-vgm-rules`、7 海外舱单 `official-cangdan-overseas-rules`。

---

### 附录 C：海管家上游接口、Whale NAS 与标准 MCP Apps 安全红线速查表

#### C.1 海管家上游身份与 Capability Host 鉴权红线

| 项目 | 精确接口 / 规则 | 安全红线 |
| --- | --- | --- |
| **权威验票** | `GET {WHALE_BASE_URL}/whale-user-center/whale/user/get-user-info?source=public-head`（Headers：`access-token: <token>`、`app-name: whale_common_pc`） | **严禁信任**客户端自报用户信息或网关无签名的 `whale-identity` Base64 头；所有换票与切企业必须经服务端直调此接口拿权威 `(userId, enterpriseId)`。 |
| **企业列表与切换** | `GET /whale-user-center/whale/enterprise/user-enterprise-auth-list?source=public-head`；`POST /whale-user-center/whale/login/switch-enterprise?source=public-head`（Body `{ "enterpriseId": ... }`）；`POST /whale-user-center/whale/login/auto-logout` | 切换后须再次调用 `get-user-info` 确认生效 `enterpriseId`，随后签发目标 `ownerKey` 对应的 Fairy JWT。 |
| **`ownerKey` 隔离键** | `enterpriseId > 0 ? "${enterpriseId}:${userId}" : "personal:${userId}"` | `haibuddy_user_bindings` 强制 `owner_key UNIQUE` 映射 1 个独立 Fairy `users.id (UUID)`；`access-token` 须以 AES-256-GCM 密文落库，严禁明文存储或打印日志。 |
| **Capability Host 每轮透传头** | `Authorization: Bearer <serviceSecret>`、`access-token: <用户 token>`、`x-hb-conversation-id`、`x-hb-run-id`、`x-hb-idempotency-key`、`x-hb-trace-id` | 仅 `/mcp/knowledge` 仅需服务端 `X-Service-Token`/`Bearer`；其余业务能力包必须按当前会话 `ownerKey` 解密注入用户 `access-token`。 |

#### C.2 Whale NAS 文件流转与安全红线

| 环节 | 精确接口与参数 | 必须遵守的工程安全红线 |
| --- | --- | --- |
| **上行上传** | `POST {nasUploadUrl}`（`multipart/form-data`：`multipartFile`、`type="manifest"`、`relevanceId="xxx"`、`downloadFileName=<name>`；Headers：`access-token`、`app-name: hai_buddy`） | **64 位雪花 `fileId` 无损解码**：响应 `{ "code": 200, "data": <id> }` 中 `data` 可能超出 53 位 IEEE-754 精度。Go 端使用 `json.Decoder.UseNumber()` / `json.RawMessage`，Swift 端使用 `Int64`/`String` 双解码器转为 `String`，严禁转 `float64`/`Double`。 |
| **上行 `hb-file` 懒桥接** | 旁路表 `haibuddy_attachment_refs(attachment_id PK, fairy_user_id, haibuddy_file_id, nas_filename)` | 工具入参替换前强制校验 `attachment_id` 归属当前 `fairy_user_id`；命中缓存 0ms 复用，未命中再流式上传 NAS；绝不修改 Fairy `attachments` 表约束与 `StorageRouter`。 |
| **下行读取与重定向回拉** | `GET {nasReadBaseUrl}/{fileId}` 或 `hai-buddy-biz GET /api/files/read?fileId=...` | **严格限制 `<= 3` 跳重定向**；校验重定向目标属于白名单 COS 域名（如 `*.hgj.com` / 授权 COS 域）；**跟随 `301/302` 重定向跳转时必须强制剥离 `access-token` 请求头**，防止凭证泄露给对象存储外域。 |

#### C.3 标准 MCP Apps (`io.modelcontextprotocol/ui`) 沙箱与 `sdui-v1.html` 兼容边界

| 安全与协议维度 | 强制规范基线 |
| --- | --- |
| **协议标准与资源上限** | 遵循 `io.modelcontextprotocol/ui`、MIME `text/html;profile=mcp-app`、JSON-RPC 2.0 `2026-01-26`；ToolHub 自动重写 URI 为 `ui://<toolSlug>/...`，单资源体上限 `8 MiB`，支持 `ETag / 304`。 |
| **沙箱隔离与 CSP** | `WKWebView` 仅加载自定义隔离 Scheme **`fairy-mcp-app://sandbox/`**；禁用本地文件读取与自由页面导航；服务端合并 `_meta.ui.csp` 并注入强化 `<meta http-equiv="Content-Security-Policy">`（默认 `default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data: https:; connect-src 'none'`——**严禁卡片 HTML 直连公网/内网 API 或持有任何 Token**）。 |
| **宿主桥接与写操作拦截** | 握手流程：`ui/initialize` → `ui/notifications/initialized` → 推送 `tool-input` / `tool-result`；`tools/call` 经 `POST /v1/mcp-apps/tools/call` 代理（并发上限 `16`），破坏性写工具首调返回 `confirmation_required` 并弹出双端原生确认框，确认后带 `user_confirmed: true` 执行并广播 `SSEEventUIBlockUpdated`；`ui/open-link` 仅放行无凭证 `https://` 交系统浏览器打开；`ui/message` 限 `3s` 冷却、上限 `10,000` 字符。 |
| **UI 体验与内存治理** | 内联态禁滚自适应高度 `120–560pt` + 右上角一键「全屏展开」Sheet；亮/暗主题与语言切换实时推送 `ui/notifications/host-context-changed`（同步 Fairy Monochrome CSS 变量）；离屏或久远历史卡片降级为原生轻量占位视图（`title` + `status` + `fallback_markdown` +「展开交互视图」）防多 WebView 内存膨胀；销毁时显式解除 `WKScriptMessageHandler` 防循环引用。 |
| **存量 `CardV1` 兼容边界** | 100% 隔离在 `server/internal/haibuddy/`：纯只读简卡直译为原生 `summary_card`；含 `form`/`table`/`attachment_list`/`call_ui_tool` 的复杂存量卡包装为标准 `mcp_app`（`resource_uri = "ui://haibuddy-compat/sdui-v1.html"`，~30KB 单文件通用渲染器），由服务端自动补全私有 `cardContext` 与用户 `access-token`；上游升级原生 `ui://` 后自动直出，**Fairy 客户端始终保持 0 行 HaiBuddy 私有 `CardV1` 代码**。 |
