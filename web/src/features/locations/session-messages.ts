export const locationSessionClear = {
  sessionCleared: '登入狀態已變更',
  sessionClearedHelp: '此頁的位置名稱、代碼、未送出輸入與審閱內容已清除。請重新登入後再開啟資料。',
  sessionClearedUncertain: '如果先前已送出請求，伺服器可能已完成；重新登入後請先核對目前資料。原請求代碼已清除，無法在此頁重試，也不會自動重送。',
} as const

export const locationRestore = {
  title: '離開前的位置資料已清除',
  help: '離開前的位置畫面、未送出輸入、審閱內容與原請求代碼已清除。如果請求先前已送出，伺服器可能已完成；請先核對目前資料，本頁無法使用原代碼重試，也不會自動重送。',
} as const
