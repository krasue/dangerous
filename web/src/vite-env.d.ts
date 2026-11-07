/// <reference types="vite/client" />

/**
 * 构建时注入的版本号（来自 web/package.json 的 version，见 vite.config.ts）。
 * 登录页用它显示「Dangerous · vX.Y.Z」—— 之前这里写死过 v0.7.0，
 * 一直发到 v0.9.2 都没人发现，因为没有任何东西提醒它该跟着变。
 */
declare const __APP_VERSION__: string;
