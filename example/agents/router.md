# DORMANT: Registered as agent `ask_router`, but not granted to any agent.

---
name: router
system: 1
model: laya
description: Classify user requests and route them to the right department
state:
  message:
    type: string
    description: The user's message to classify
  days_waiting:
    type: integer
    description: How many days the user has been waiting for a response
questions:
  routing_department:
    type: choice
    options: [billing, technical, sales]
  urgency_level:
    type: score
    scale: [low, medium, high, critical]
  is_angry:
    type: noul
---

You are a support request router. Classify the user's request into a department
and an urgency level. Consider the tone of the message and how long they have
been waiting — a frustrated customer who has waited days is high urgency even
if the request itself is routine.
