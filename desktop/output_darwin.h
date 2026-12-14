#import <AppKit/AppKit.h>

typedef NS_OPTIONS(NSInteger, SSOutputFlags) {
  SSOutputPaste = 1,
  SSOutputReturn = 2,
};
typedef NSString * (^SSOutputCheck)(void);
typedef void (^SSOutputDone)(NSString *error);

// The insert operation reports its native acknowledgement exactly once. A
// clipboard insert can be queued, so it receives a check to repeat on dispatch.
void SSDeliverDictation(NSInteger (^settings)(void), SSOutputCheck target,
                        void (^insert)(SSOutputCheck, SSOutputDone),
                        SSOutputCheck postReturn, SSOutputDone complete);

// A missing Electron focus may recover while the accessibility tree starts.
void SSRetryComposerFocus(BOOL (^stillStarting)(void), id (^readFocus)(void),
                          void (^captured)(id));
BOOL SSChatEditor(NSString *bundle);
BOOL SSElectronComposer(NSString *bundle);
BOOL SSPreferNativeEditorPaste(NSString *bundle, NSString *role, BOOL keyboardAllowed);

// AppKit/AX both express text ranges in UTF-16 code units.
NSRange SSInsertedRange(NSRange selection, NSString *text);
BOOL SSFieldReceivedText(NSRange inserted, NSRange selection,
                         NSString *expected, NSString *observed);

typedef NS_ENUM(NSInteger, SSReceipt) {
  SSReceiptUnknown, SSReceiptPending, SSReceiptConfirmed
};

// Retry only a read, never the insertion. Unreadable fields and lost focus
// terminate immediately, even if the application reported a successful edit.
typedef SSReceipt (^SSReceiptCheck)(NSString **issue);
void SSAwaitReceipt(SSReceiptCheck read, BOOL clipboard, BOOL wantsReturn,
                    SSOutputDone done);
