function b64urlToBuffer(value: string): ArrayBuffer {
  const padded = value.replace(/-/g, '+').replace(/_/g, '/') + '==='.slice((value.length + 3) % 4)
  const binary = atob(padded)
  const bytes = new Uint8Array(binary.length)
  for (let i = 0; i < binary.length; i += 1) bytes[i] = binary.charCodeAt(i)
  return bytes.buffer
}

function bufferToB64url(buffer: ArrayBuffer | null | undefined): string {
  if (!buffer) return ''
  const bytes = new Uint8Array(buffer)
  let binary = ''
  for (let i = 0; i < bytes.length; i += 1) binary += String.fromCharCode(bytes[i])
  return btoa(binary).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')
}

export function passkeysSupported(): boolean {
  return typeof window !== 'undefined' && typeof window.PublicKeyCredential !== 'undefined' && !!navigator.credentials
}

export async function createPasskeyCredential(options: Record<string, unknown>, name: string) {
  const user = options.user as { id: string; name: string; displayName: string }
  const excludeCredentials = ((options.excludeCredentials as Array<Record<string, unknown>>) || []).map((item) => ({
    ...item,
    id: b64urlToBuffer(item.id as string),
  }))
  const publicKey = {
    ...options,
    challenge: b64urlToBuffer(options.challenge as string),
    user: { ...user, id: b64urlToBuffer(user.id) },
    excludeCredentials,
  } as unknown as PublicKeyCredentialCreationOptions
  const credential = (await navigator.credentials.create({ publicKey })) as PublicKeyCredential | null
  if (!credential) throw new Error('Passkey creation was cancelled.')
  const response = credential.response as AuthenticatorAttestationResponse
  const transports = typeof response.getTransports === 'function' ? response.getTransports().join(',') : ''
  return {
    name,
    transports,
    credential: {
      id: credential.id,
      rawId: bufferToB64url(credential.rawId),
      type: credential.type,
      transports,
      response: {
        clientDataJSON: bufferToB64url(response.clientDataJSON),
        attestationObject: bufferToB64url(response.attestationObject),
      },
    },
  }
}

export async function getPasskeyAssertion(options: Record<string, unknown>, username: string) {
  const allowCredentials = ((options.allowCredentials as Array<Record<string, unknown>>) || []).map((item) => ({
    ...item,
    id: b64urlToBuffer(item.id as string),
  }))
  const publicKey = {
    ...options,
    challenge: b64urlToBuffer(options.challenge as string),
    allowCredentials,
  } as unknown as PublicKeyCredentialRequestOptions
  const credential = (await navigator.credentials.get({ publicKey })) as PublicKeyCredential | null
  if (!credential) throw new Error('Passkey sign-in was cancelled.')
  const response = credential.response as AuthenticatorAssertionResponse
  return {
    username,
    credential: {
      id: credential.id,
      rawId: bufferToB64url(credential.rawId),
      type: credential.type,
      response: {
        clientDataJSON: bufferToB64url(response.clientDataJSON),
        authenticatorData: bufferToB64url(response.authenticatorData),
        signature: bufferToB64url(response.signature),
        userHandle: response.userHandle ? bufferToB64url(response.userHandle) : undefined,
      },
    },
  }
}
