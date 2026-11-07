// 前后端共享的账号视图类型（脱敏，绝不含密码/手机号密文）。

export interface AccountView {
  id: number;
  username: string;
  nickname: string;
  gender: number | null;
  avatar_object: string | null; // 对象存储键，非访问地址；头像上传尚未开放
  status: string;
  role: string;
  is_admin: boolean;
}

export interface MeResponse extends AccountView {
  must_change_password: boolean;
}

export interface PendingItem extends AccountView {
  phone: string;
  created_at: string;
}

export interface LoginResponse {
  token: string;
  account: AccountView;
  must_change_password: boolean;
}

/** PATCH /me/profile 请求体：只提交发生变化的字段，gender: null 表示清空。 */
export interface UpdateProfileRequest {
  nickname?: string;
  gender?: number | null;
}

/** PATCH /me/profile 响应：与 /me 一致的脱敏账号视图。 */
export type UpdateProfileResponse = AccountView;

/** GET /me/qrcode 响应：真实名片数据，不含任何敏感信息。 */
export interface QrcodeResponse {
  payload: string;
  username: string;
  nickname: string;
}

/** 外观偏好：跟随系统（默认）/ 强制浅色 / 强制深色。 */
export type ThemePreference = 'auto' | 'light' | 'dark';

export const statusLabel: Record<string, string> = {
  active: '已通过',
  pending: '待审批',
  rejected: '已拒绝',
  disabled: '已封禁',
};

export const roleLabel: Record<string, string> = {
  admin: '管理员',
  approver: '审批员',
  user: '普通用户',
};

export const genderLabel: Record<string, string> = {
  '0': '保密',
  '1': '男',
  '2': '女',
};

/** 把后端的 gender 取值转成中文；null 表示未设置。 */
export function genderText(gender: number | null): string {
  if (gender === null) return '未设置';
  return genderLabel[String(gender)] ?? '未知';
}
