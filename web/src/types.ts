// 前后端共享的账号视图类型（脱敏，绝不含密码/手机号密文）。

export interface AccountView {
  id: number;
  username: string;
  nickname: string;
  gender: number | null;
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
