#import <Foundation/Foundation.h>

// Call only after microphone authorization. An empty UID means the current
// system default. The second attempt occurs before audio capture starts.
BOOL SSPrepareMicrophone(NSString *preferred, BOOL (^prepare)(NSString *uid),
                         BOOL *usedDefaultFallback);
